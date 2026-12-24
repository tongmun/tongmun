# 공용 PostgreSQL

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
