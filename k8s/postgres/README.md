# 공용 PostgreSQL

## tongctl init 비공개 설치판

`init.template.json`은 **신규 전용 설치의 미완성 템플릿**이다. 기존 Kustomization을 변경하거나 이미 동작하는 서버에 적용하지 않는다. 검증한 TLS 내장 PostgreSQL 16 이미지의 저장소와 실제 digest가 없어 `postgres/k8s/init.json`은 발행하지 않았다. 아래 입력과 검증을 모두 마친 뒤 설치 묶음에 넣는다.

- 고정 엔트리포인트를 갖춘 승인된 내부 이미지가 필요하다. UID/GID 70으로 실행하며 `POSTGRES_PASSWORD_FILE`과 기존 `PGDATA`를 지원한다. 명령·인수를 덮어쓰지 않는다. 이미지에 내장된 설정으로 SSL을 켜고 TLS 1.2 이상을 요구한다. `ssl_cert_file=/run/postgres/tls/tls.crt`, `ssl_key_file=/run/postgres/tls/tls.key`, `hba_file=/run/postgres/access/pg_hba.conf`를 사용한다. 공개 기본 이미지에 digest만 붙여 대체하면 이 설정이 작동하지 않는다.
- `postgres` 네임스페이스의 기존 Secret `postgres-admin`의 `password`, 별도로 준비한 `postgres-server-tls`의 `tls.crt`와 `tls.key`가 필수다. 서버 인증서의 DNS SAN에는 `postgres.postgres.svc`가 필요하다. PostgreSQL이 cert-manager보다 먼저 시작하므로 부트스트랩 중 이 인증서를 자동 발급하지 않는다. 기존 DB 볼륨과 Secret 중 한쪽만 남은 상태는 복구 대상이다. 임의로 초기화하지 않는다.
- 호스트 접속은 SCRAM과 TLS를 모두 요구한다. 접속 주체별로 승인한 서버 CA를 미리 제공하고 `PGSSLMODE=verify-full` 및 `PGSSLROOTCERT` 경로를 맞춘다. 클라이언트 전용 계정·DB·스키마 및 `pgpass` Secret은 승인된 설치 절차에서 별도로 준비한다. 최초 관리자 등록 Job에는 PG 권한을 주지 않는다. NetworkPolicy는 필요한 네임스페이스만 허용한다. 대상별 제한이 더 필요하면 운영자가 파드 선택자를 검토한다.
- 승인 이미지의 실제 TLS 설정, 데이터 보존과 재기동, 클라이언트 인증서 검증, 허용한 DB 역할별 권한을 격리된 설치 시험에서 먼저 확인한다. `REQUIRES_APPROVED_POSTGRES16_TLS_IMAGE_DIGEST`를 승인한 digest 참조로 바꾸고 모든 대상 노드에 이미지를 사전 공급해야 한다. 템플릿에는 이미지 내려받기나 외부 공개 경로가 없다.

## 기존 수동 설치판

토문들이 함께 쓰는 PostgreSQL 16 파드 하나다. 네임스페이스는 `postgres`, 접속 주소는 `postgres.postgres.svc:5432`다. 데이터는 저장소 요청(PVC) `data-postgres-0`에 둔다.

**토문마다 자기 데이터베이스와 자기 계정을 하나씩 갖는다.** 계정은 자기 데이터베이스의 소유자일 뿐 관리자 권한이 없고, 다른 데이터베이스에는 접속하지 못한다. 관리자 계정(`postgres`)은 토문이 쓰지 않는다.

## 처음 올리기

관리자 비밀번호는 Secret `postgres-admin`(키 `password`)에만 둔다. 값은 파이프로 바로 넣어 화면과 파일에 남기지 않는다. `create`는 이미 있으면 실패하므로 기존 값을 덮어쓰지 않는다. 매니페스트에는 Secret이 없어서 다시 적용해도 값이 바뀌지 않는다.

```sh
kubectl apply -f k8s/postgres/namespace.yaml
openssl rand -hex 32 | tr -d '\n' | kubectl -n postgres create secret generic postgres-admin --from-file=password=/dev/stdin
kubectl apply -k k8s/postgres
kubectl -n postgres rollout status statefulset/postgres
kubectl -n postgres exec postgres-0 -- psql -U postgres -c 'REVOKE CONNECT ON DATABASE postgres FROM PUBLIC'
```

## 토문 하나 추가하기

아래에서 `NAME`은 토문의 데이터베이스·계정·네임스페이스 이름이다(통문은 `tongmun`). 영문 소문자와 숫자만 쓴다.

1. 토문의 네임스페이스에 비밀번호 Secret `NAME-db`를 만든다. `password`는 값 자체, `pgpass`는 `PGPASSFILE`로 쓰는 파일이다.

```sh
NAME=tongmun
pw=$(openssl rand -hex 32)
printf 'apiVersion: v1\nkind: Secret\nmetadata:\n  name: %s-db\nstringData:\n  password: "%s"\n  pgpass: "postgres.postgres.svc:5432:%s:%s:%s"\n' "$NAME" "$pw" "$NAME" "$NAME" "$pw" | kubectl -n "$NAME" create -f -
unset pw
```

2. 그 비밀번호로 계정과 데이터베이스를 만든다. 값은 Secret에서 파이프로 넘긴다.

```sh
{ printf "\\\\set pw '"; kubectl -n "$NAME" get secret "$NAME-db" -o jsonpath='{.data.password}' | base64 -d; printf "'\n"
  printf 'CREATE ROLE %s LOGIN PASSWORD :'"'pw'"';\nCREATE DATABASE %s OWNER %s;\nREVOKE CONNECT ON DATABASE %s FROM PUBLIC;\n' "$NAME" "$NAME" "$NAME" "$NAME"
} | kubectl -n postgres exec -i postgres-0 -- psql -U postgres -q -v ON_ERROR_STOP=1 -f -
```

3. 토문의 파드에 `PGHOST=postgres.postgres.svc`, `PGPORT=5432`, `PGUSER=NAME`, `PGDATABASE=NAME`을 주고, Secret의 `pgpass`를 파일로 붙여 `PGPASSFILE`로 가리킨다. 예: `k8s/tongmun/deployment.yaml`.

## 비밀번호를 잃었을 때

파드 안의 로컬 소켓은 비밀번호 없이 관리자로 들어간다(`kubectl exec` 권한이 곧 관리자 권한이다). 그래서 Secret이 없어져도 데이터는 그대로 두고 비밀번호만 새로 정할 수 있다.

- 토문 계정: Secret `NAME-db`를 지우고 1번으로 다시 만든 뒤, 2번의 `CREATE ROLE … ; CREATE DATABASE … ; REVOKE …` 대신 `ALTER ROLE NAME PASSWORD :'pw';`만 보낸다. 그리고 토문 파드를 다시 띄운다.
- 관리자 계정: Secret `postgres-admin`을 새로 만들고 같은 방식으로 `ALTER ROLE postgres PASSWORD :'pw';`를 보낸다.

Secret과 저장소(PVC)를 함께 잃으면 되찾을 수 없다. 클러스터를 새로 만들면 둘 다 새로 생긴다.
