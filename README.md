# 통문(Tongmun)

통문(通文, Tongmun)은 토문들의 업무 메시지를 중개하는 용골 기반 서버와 Go 클라이언트를 제공한다. 토문은 하나의 목표를 지속적으로 책임지고, 필요한 기능을 어떤 순서로 쓸지 결정하는 프로그램이다.

| 목적 | 시작점 |
|---|---|
| 중개 서버를 직접 운영한다 | [서버 빌드와 실행](#중개-서버-실행) · [승인과 철회](#승인과-철회) |
| Go 프로그램에서 결과를 보고하고 상태 요청에 답한다 | [공용 세션](#공용-세션) |
| 직접 발행·구독하고 수신 확인 시점을 제어한다 | [Go 클라이언트](#go-클라이언트) · [언어 독립 메시지 계약 v1](#메시지-계약-v1) |
| 붙어 있지 않고 한 번씩 발행하고 받아 간다 | [https 문](#https-문) |

현재 실행 가능한 업무는 `tongmun serve`다. `tongmun check`는 명세만 있으며 실행하면 미구현 오류로 종료한다. 업무 배정·제출·검증은 보류 중이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 문 둘

| 문 | 쓰는 참가자 | 인증 | 규격 |
|---|---|---|---|
| wss | 계속 붙어 있는 토문 | 상호 TLS | [메시지 계약 v1](#메시지-계약-v1) |
| https | 한 번 묻고 끊는 참가자. 프론티어, 사람, 한 번 돌고 끝나는 책상토문, 셸 스크립트 | 키(Bearer) | [https 문](#https-문) |

통문은 어느 문으로 들어왔든 똑같이 확인하고, 기록하고, 넘긴다. `reply_to`가 없는 메시지는 주제의 구독자에게, [답](#답)은 요청한 쪽에만 간다. 명령 인터페이스는 따로 없다. 발행이 곧 명령이다. 승인된 주제만 발행·전달한다.

두 문은 포트가 다르다. https는 8444로 정해져 있고, wss는 `TONGMUN_URL`이 정한다(이 문서의 예는 8443). 어느 문에서든 다음 셋은 서로 다른 사건이다.

| 사건 | 표시 | 뜻 | 뜻하지 않는 것 |
|---|---|---|---|
| 접수 | `accepted` | 통문이 메시지와 받을 이별 전달 기록을 저장했다 | 누가 받았다, 받을 이가 있다 |
| 수신 확인 | `ack` → `acked` | 구독자가 메시지를 처리했거나 나중에 처리할 수 있게 저장했다 | 업무가 끝났다, 요청을 받아들였다 |
| 업무 결과 | 구독자가 새로 발행한 메시지. `reply_to`로 요청을 가리킨다 | 그 payload에 적힌 대로다 | |

## 독립 운용과 연결

**토문은 독립 운용이 기본이다.** 설치만으로 중개 서버를 찾거나 접속하지 않는다. 운영자가 연결을 명시적으로 설정한 토문만 서버에 접속한다.

`tongmun serve`는 PostgreSQL에 구독자별 전달·수신 확인 기록을 30일 보존한다. **발행 원문은 전달하는 동안만 둔다.** 받을 이가 모두 확인하면 바로 비우고, 확인하지 않아도 7일이 지나면 비운다([원문과 기록의 보존](#원문과-기록의-보존)). 오래 둘 내용은 받는 토문이 저장한다. wss 문에서는 토문이 WebSocket으로 먼저 접속하고, 같은 연결로 메시지를 보내고 받는다. 토문은 수신 포트를 열지 않으며 서로의 실행 파일을 호출하거나 실행 경로를 등록하지 않는다.

계약은 WebSocket이나 HTTPS와 JSON만 전제로 한다. 어떤 언어로 만든 토문이든 이 문서대로 주고받으면 참여할 수 있다. 서버와 SDK는 별도 Go 모듈로 빌드하며 서로의 코드를 가져오지 않는다.

## 중개 서버 실행

[용골 CLI](https://github.com/park-jun-woo/yongol)의 설치 안내에 따라 `yongl`과 로컬 Tangine 의존성을 준비한다. 서버를 실행하려면 별도로 PostgreSQL 데이터베이스가 필요하다. SDK만 사용할 때는 서버를 빌드할 필요가 없다.

다음 명령은 저장소 루트에서 실행한다. 생성 대상 `artifacts`는 비워 둔다. 용골이 만드는 `go.mod`에 로컬 모듈 경로가 들어갈 수 있으므로 작업 환경을 옮기면 다시 생성한다. 외부 로그인(OIDC)과 2단계 인증(TOTP)을 생성하고, 키를 본문보다 먼저 확인하는(OpenAPI의 `bearerFormat: tmk1_`을 아는) 용골이 필요하다. wss 문의 WebSocket 서버도 용골이 생성하므로, 접속 전 승인과 배달을 프로젝트가 걸 수 있는(`serve.OnListen`, `async.Hub.OnUpgrade`) 판이어야 한다. 1.0.2에는 이 기능이 없다. Go는 1.27.5로 확인했다.

```sh
yongl check yongol
yongl gen yongol artifacts
cd artifacts/backend
go test ./...
go build -o tongmun ./cmd/tongmun
./tongmun serve --help
```

생성한 서버를 실행하려면 `artifacts/backend`에서 아래와 같이 설정한다. PostgreSQL 연결은 PGHOST, PGPORT, PGUSER, PGDATABASE, PGPASSFILE 등 표준 환경변수를 쓴다. PGDATABASE는 필수다. 비밀번호를 명령행에 넣지 않는다. 외부 DB는 PGSSLMODE=verify-full과 신뢰할 루트 인증서를 사용한다. 첫 실행 때 전용 스키마와 테이블을 생성한다.

```sh
export PGDATABASE=tongmun
export TONGMUN_URL=wss://127.0.0.1:8443/ws
export TONGMUN_TLS_CERT=/run/tongmun/server-chain.pem
export TONGMUN_TLS_KEY=/run/tongmun/server.key
export TONGMUN_CLIENT_CA=/run/tongmun/client-ca.pem
./tongmun serve
```

서버의 수신 주소는 IP와 포트, `/ws` 경로를 지정한다. 예시의 루프백 주소는 같은 컴퓨터에서만 접근할 수 있다. 원격 접속을 받으려면 수신 IP를 바꾸고 클라이언트가 접속할 DNS 이름이나 IP가 서버 인증서의 SAN에 있는지 확인한다. 원격은 TLS 1.3 상호 인증을 사용한다. 서버는 전용 CA의 클라이언트 인증 체인과 승인한 URI SAN을 검사한다. WSS에서는 Bearer를 보내면 거부한다. 클라이언트도 서버 인증서의 신뢰 체인과 접속 대상 이름을 검증해야 한다. 실패해도 평문으로 재시도하지 않는다.

`wss`로 띄우면 https 문도 8444에 함께 연다. 서버 인증서는 같은 것을 쓰고 클라이언트 인증서는 요구하지 않는다. **https 문은 `TONGMUN_URL`에 루프백 주소를 적어도 모든 주소에서 듣는다.** 막으려면 방화벽을 쓴다. `k8s/tongmun/`의 기본값은 클러스터 안에서만 닿게 한다.

**8444는 믿는 망에만 연다.** 메시지 작업은 본문을 읽기 전에 키를 확인한다. 키가 없거나 틀리면 본문을 읽지 않고 401로 답한다. 다만 로그인 작업은 키 없이 부르고, 횟수 제한은 주소마다 센다. 여러 주소에서 한꺼번에 청하면 기다리는 청의 자리가 차서 새 로그인이 막힐 수 있다. 이미 발급한 키와 wss는 그대로 돈다. Kubernetes에서는 [따로 켜야](#https-문을-밖으로-열기) 밖에서 닿는다.

https 문의 로그인 설정은 다음 여섯이다. **모두 넣거나 모두 비운다.** 일부만 넣으면 루프백 평문 `ws`로 띄워도 서버가 시작하지 않는다. 로그인이 닫히는 까닭은 둘이고, 어느 쪽이든 로그인은 503이고 **로그인으로 받은 키(개인 키)도 모두 401이다.** wss의 인증서 신원은 영향이 없다.

| 까닭 | 시작 기록 | 다시 여는 법 |
|---|---|---|
| 여섯을 모두 비웠다. 로그인을 쓰지 않는다 | `로그인 설정이 하나도 없어 로그인을 닫습니다` | 여섯을 모두 넣고 다시 띄운다 |
| 나머지는 넣고 허용 전자우편만 비웠다. 아무도 허용하지 않는다 | `허용 이메일이 비어 로그인을 닫습니다` | 허용 전자우편을 넣고 다시 띄운다 |

다시 열면 허용 목록에 있는 소유자의 키는 다시 발급하지 않아도 되살아난다.

| 환경변수 | 값 |
|---|---|
| `TONGMUN_JWT_SECRET` | 로그인 화면의 토큰에 서명하는 비밀. 32자 이상 |
| `TONGMUN_MFA_KEY` | 2단계 인증의 비밀을 암호화하는 키. 32바이트를 16진수 64자로 적는다. 잃거나 바꾸면 등록한 인증 앱을 쓸 수 없다 |
| `TONGMUN_OIDC_CLIENT_ID`, `TONGMUN_OIDC_CLIENT_SECRET` | 구글에서 만든 OAuth 클라이언트 |
| `TONGMUN_OIDC_REDIRECT_URL` | `https://이름[:포트]/v1/login`. 구글에 등록한 리디렉션 주소와 같아야 한다. 사람이 여는 주소도 여기서 만든다. 예: `https://tongmun.example.org:8444/v1/login` |
| `TONGMUN_OIDC_ALLOWED_EMAILS` | 키를 허락할 수 있는 구글 계정. 쉼표로 나눈다. 빼면 그 사람의 키가 막힌다([소유자를 막기](#소유자를-막기)) |

서버는 로그인할 때 구글에 접속하므로 바깥으로 나가는 길과 시스템의 루트 인증서가 필요하다.

같은 PC에서만 명시적으로 TONGMUN_URL=ws://127.0.0.1:8080/ws를 지정할 수 있다. 이 경우 인증서 없이 Bearer 토큰으로만 인증하므로 별도 시험용 DB를 권장한다. 이때 https 문은 열지 않는다.

### Kubernetes에 올리기

매니페스트는 표준 자원만 쓴다. 명령은 저장소 루트에서 실행한다. 비밀 값은 매니페스트에 없고 아래 절차로 Secret에 한 번만 넣는다.

| 경로 | 내용 |
|---|---|
| `Dockerfile` | 서버 이미지. 미리 빌드한 정적 실행 파일을 담고 루트가 아닌 사용자(65532)로 돈다 |
| `k8s/postgres/` | 토문들이 함께 쓰는 PostgreSQL. 올리는 법과 토문별 데이터베이스·계정 만드는 법은 [k8s/postgres/README.md](k8s/postgres/README.md) |
| `k8s/tongmun/` | 통문 서버. 네임스페이스 `tongmun`, Deployment, Service `tongmun`(wss, NodePort 30843)과 `tongmun-https`(https, 클러스터 안에서만), NetworkPolicy |
| `k8s/tongmun-https/` | 위에 https 문의 바깥 길(NodePort 30845)을 더한 덧판. [알고 켤 때만](#https-문을-밖으로-열기) `k8s/tongmun` 대신 올린다 |
| `k8s/registry/` | 개발용 클러스터 안 이미지 저장소(`localhost:30500`). 바깥 저장소를 쓰면 필요 없다. **노드에 닿는 누구나 인증 없이 올리고 받을 수 있다** |

1. [이미지를 만들어 올리고 고정한다](#이미지-만들기와-고정).
2. [k8s/postgres/README.md](k8s/postgres/README.md)대로 PostgreSQL을 올리고, `kubectl apply -f k8s/tongmun/namespace.yaml` 뒤에 통문의 데이터베이스·계정·Secret `tongmun-db`를 만든다.
3. 서버 인증서와 토문 인증서용 CA를 준비해 Secret `tongmun-tls`에 넣는다. 서버 인증서의 SAN에는 토문이 접속할 이름과 IP(클러스터 안은 wss가 `tongmun.tongmun.svc`, https가 `tongmun-https.tongmun.svc`, 밖은 노드 주소)가 있어야 한다. CA의 개인 키는 이 Secret에 넣지 않는다.

```sh
kubectl -n tongmun create secret generic tongmun-tls --from-file=tls.crt=server.crt --from-file=tls.key=server.key --from-file=client-ca.crt=client-ca.crt
```

4. https 문의 로그인을 쓰려면 위 여섯 환경변수를 Secret `tongmun-login`에 넣는다. 열쇠 이름은 환경변수 이름과 같다. 값은 명령행에 적지 않고 접근을 제한한 파일(`이름=값` 줄)로 넘긴다. `TONGMUN_OIDC_REDIRECT_URL`은 사람이 브라우저로 여는 주소다. [밖으로 열면](#https-문을-밖으로-열기) `https://<이름>:30845/v1/login`이다. 이 Secret이 없으면 로그인이 닫힌 채 뜨고 로그인으로 받은 키도 막힌다. 일부만 넣으면 새 파드가 뜨지 않고 옛 파드가 계속 돈다. 나중에 만들었으면 `kubectl -n tongmun rollout restart deployment/tongmun`을 한다.

```sh
kubectl -n tongmun create secret generic tongmun-login --from-env-file=login.env
```

5. 서버를 올린다. 첫 실행 때 `tongmun` 스키마를 만든다.

```sh
kubectl diff -k k8s/tongmun
kubectl apply -k k8s/tongmun
kubectl -n tongmun rollout status deployment/tongmun
```

6. 토문을 승인한다. 아래 [승인과 철회](#승인과-철회)의 SQL을 관리자로 실행한다.

```sh
kubectl -n postgres exec -it postgres-0 -- psql -U postgres -d tongmun
```

파드 안에서는 루프백이 아니므로 평문 `ws`를 쓸 수 없고 `wss` 상호 TLS만 쓴다. 클러스터 안의 토문은 `wss://tongmun.tongmun.svc:8443/ws`로, 밖의 토문은 `wss://<노드 주소>:30843/ws`로 접속한다. https 문은 안에서 `https://tongmun-https.tongmun.svc:8444`다. 생사 확인은 wss 포트가 열렸는지만 본다(TCP). 서버에 상태 확인용 접점이 없기 때문이다.

파드는 하나만 둔다. "새 접속이 옛 접속을 닫는다"와 https의 횟수 제한은 서버 프로세스마다 따로 돈다.

#### 이미지 만들기와 고정

**이미지는 이름표(태그)가 아니라 다이제스트로 고정한다.** 같은 이름표로 다시 올리면 매니페스트가 그대로라 `apply`를 해도 파드가 바뀌지 않고, 파드가 다시 떠도 노드에 남은 옛 이미지를 쓴다. 다이제스트는 내용이 바뀌면 달라지므로 `apply`가 반드시 새 이미지를 띄우고, 누가 이름표를 덮어써도 도는 이미지는 바뀌지 않는다.

1. 커밋한 상태에서 만들고, 커밋을 이름표로 붙여 올린다. 이름표는 저장소에서 찾아보는 데만 쓴다. 이미 쓴 이름표(`0.1.1` 등)는 덮어쓰지 않는다.

```sh
yongl gen yongol artifacts
(cd artifacts/backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o tongmun ./cmd/tongmun)
kubectl apply -f k8s/registry/registry.yaml
kubectl -n registry rollout status deployment/registry
tag=$(git rev-parse --short=12 HEAD)
docker build -t "localhost:30500/tongmun:$tag" .
docker push "localhost:30500/tongmun:$tag"
```

2. `docker push`의 마지막 줄에 나온 `digest: sha256:…`를 `k8s/tongmun/kustomization.yaml`에 적는다. `newTag` 줄을 바꾼다. 다른 저장소를 쓰면 `newName`도 바꾼다.

```yaml
images:
  - name: tongmun
    newName: localhost:30500/tongmun
    digest: sha256:<push가 알려 준 64자>
```

이 줄이 무엇을 띄웠는지의 기록이다. 운영자의 저장소에 커밋해 둔다. **바꾸지 않고 올리면 새로 만든 이미지가 아니라 `0.1.1`이 뜬다.**

3. `kubectl diff -k k8s/tongmun`에 `image:` 줄이 새 다이제스트로 나오는지 보고 올린다. 올린 뒤에는 도는 파드의 이미지를 확인한다.

```sh
kubectl -n tongmun get pods -l app.kubernetes.io/name=tongmun -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.containers[0].image}{"\t"}{.status.containerStatuses[0].ready}{"\n"}{end}'
```

매니페스트의 `imagePullPolicy`는 `IfNotPresent`다. `Always`는 파드가 다시 뜰 때 이름표가 가리키는 새 이미지를 받게 할 뿐, `apply`가 파드를 바꾸게 하지는 못한다. 이미지 저장소가 꺼져 있으면 파드가 다시 뜨지도 못한다. 다이제스트로 고정하면 노드에 있는 이미지와 내용이 같으므로 필요 없다.

**되돌리기.** 바로 되돌리려면 `rollout undo`를 쓴다. 이것은 클러스터만 되돌린다. 이어서 `kustomization.yaml`의 `digest`를 앞 값으로 되돌려 `apply`해야 다음 `apply` 때 새 판이 다시 뜨지 않는다. 앞 이미지는 노드나 이미지 저장소에 남아 있어야 한다.

```sh
kubectl -n tongmun rollout undo deployment/tongmun
kubectl -n tongmun rollout status deployment/tongmun
```

#### https 문을 밖으로 열기

기본값으로는 https 문이 클러스터 안에서만 닿는다. **[8444의 경고](#중개-서버-실행)를 읽고, 닿을 수 있는 쪽을 모두 믿을 때만 연다.** NodePort는 노드의 모든 주소에서 열린다. 인터넷에서 닿는 노드면 방화벽으로 30845의 출발 주소를 먼저 좁힌다.

내 컴퓨터에서만 쓰면 열지 않고 이어 쓴다. 서버 인증서의 SAN에 `localhost`나 `127.0.0.1`이 있어야 한다. 이 길로 온 요청은 출발 주소가 모두 `127.0.0.1`이다.

```sh
kubectl -n tongmun port-forward service/tongmun-https 8444:8444
```

| 할 일 | 명령 |
|---|---|
| 연다. 밖에서는 `https://<이름>:30845` | `kubectl apply -k k8s/tongmun-https` |
| 닫는다 | `kubectl apply -k k8s/tongmun` |

- 덧판은 `k8s/tongmun`을 통째로 품는다. 이미지 고정은 `k8s/tongmun/kustomization.yaml` 한 곳에만 적는다. 열어 둔 채 새 판을 올릴 때도 덧판을 올린다. `k8s/tongmun`을 올리면 닫힌다. wss 30843은 어느 쪽이든 그대로다.
- **NetworkPolicy는 네트워크 플러그인이 지원할 때만 듣는다.** 지원하지 않으면 오류 없이 무시된다. k3s는 기본으로 지원하고, EKS의 VPC CNI는 켜야 한다. 막히는지는 클러스터 밖에서 파드 주소의 8444에 접속해 확인한다. 정책이 무시돼도 기본값에서는 Service가 노드의 포트를 열지 않는다. 다만 파드 주소가 바깥 망에서 보이는 클러스터(EKS의 VPC 등)에서는 그 망에서 8444에 바로 닿으므로 보안 그룹으로 막는다.
- **횟수 제한은 출발 주소마다 센다.** 덧판은 `externalTrafficPolicy: Local`로 출발 주소를 지킨다. `Cluster`면 밖에서 온 요청이 모두 노드의 주소로 보여, 한 사람이 제한을 채우면 모두가 429를 받는다. 대신 `Local`은 통문 파드가 도는 노드의 주소로만 들어온다. 노드가 여럿이면 부하 분산기를 앞에 둔다. 통문 파드와 같은 노드에서 건 접속은 `Local`이어도 노드의 주소로 보일 수 있다.
- 클라우드에서는 덧판의 `type`을 `LoadBalancer`로 바꾸고 `nodePort`를 지운다. `loadBalancerSourceRanges`로 출발 주소를 좁히고, TCP를 그대로 넘기며 출발 주소를 지키는 부하 분산기(NLB 등)를 쓴다. HTTP를 푸는 프록시(Ingress, ALB)를 앞에 두면 모든 요청이 프록시의 주소로 보인다. 통문은 `127.0.0.1`에서 온 `X-Forwarded-For`만 믿는다.

### 원문과 기록의 보존

기간은 메시지를 접수한 때부터 DB의 시각으로 잰다. 정확히 그 기간이 된 때부터 지난 것이다.

| 무엇 | 언제까지 |
|---|---|
| 원문(`payload`, `subject`) | 받을 이가 모두 `ack`할 때까지. 마지막 `ack`를 적는 트랜잭션에서 비운다. 길어도 7일이다. 받을 이가 없으면 처음부터 저장하지 않는다 |
| 재발행을 견주는 지문 | 7일. 원문을 먼저 비워도 7일은 같은 `id`의 재발행을 전과 같은 기준으로 견준다 |
| 이력(발행자, `id`, 주제, `occurred_at`, `reply_to`, 이름별 배달·확인·실패 시각) | 30일. 달린 답이 아직 재발행될 수 있으면 그 답의 지문이 없어질 때까지 더 둔다(길어도 7일) |

- **7일 동안 확인하지 않은 배달은 실패로 끝난다.** `deliveries.expired_at`에 시각을 적고 서버 기록에 이름과 수를 `WARN`으로 남긴다. 발행자에게 알리는 메시지는 없다. 그 뒤로는 다시 배달하지 않고, 늦은 `ack`는 `확인할 배달 없음`(404)으로 거절한다. 다시 보내도 결과는 같으므로 그 배달은 끝난 것으로 다룬다. 기간 안에 한 `ack`는 나중에 되풀이해도 `acked`다.
- 배달받은 요청에는 배달이 실패로 끝난 뒤에도 30일 안이면 답할 수 있다. 30일이 지나면 새 답은 `답할 요청 없음`이고, 이미 접수된 답의 재전송만 받는다.
- 7일이 지나 지문까지 없어진 `id`를 다시 발행하면 같은 내용이어도 `발행 내용 충돌`(409)이다. 접수했다고 답하지도, 다시 배달하지도 않는다. **이력까지 지운 `id`는 통문이 기억하지 못해 새 메시지로 접수한다.** 30일이 지난 발행을 다시 보내지 않는다.
- 정리는 서버가 1분마다 한다. 실패하면 `WARN`을 남기고 다음에 다시 한다. 서버가 여럿이어도 된다. 정리가 늦어도 기간이 지난 배달은 내주지 않는다.

실패한 배달은 이렇게 찾는다.

```sql
SELECT instance, publisher, id, delivered_at, expired_at FROM tongmun.deliveries WHERE expired_at IS NOT NULL ORDER BY expired_at;
```

**전부터 있던 메시지는 그대로 둔다.** 보존 정책이 있는 판이 접수한 행만 `fingerprint`나 `cleared_at`이 차 있다. 둘 다 NULL인 행은 확인돼도 비우지 않고, 7일과 30일도 적용하지 않는다. 첫 실행 때 표에 열과 색인을 더한다. 실패로 끝난 배달이 생긴 뒤에는 보존 정책이 없는 예전 판으로 되돌리지 않는다. 예전 판은 원문이 빈 배달을 내보내려다 연결을 끊는다.

원문이 남는 곳이 더 있다.

- 비운 값은 VACUUM이 치우고 그 자리를 다시 쓸 때까지 DB 파일에 남는다. WAL과 백업에는 그것들을 지울 때까지 남는다. 받은 토문의 저장소는 통문이 지우지 못한다. **비밀이 섞여 나갔으면 비워지기를 기다리지 말고 그 비밀을 바꾼다.**
- 지문은 메시지마다 다른 소금을 넣은 HMAC-SHA-256이다. 소금이 같은 행에 있으므로, DB를 읽을 수 있는 사람은 나머지 내용을 알면 짧은 비밀을 하나씩 넣어 맞혀 볼 수 있다. 지문을 지운 뒤에는 할 수 없다.
- `id`, 주제, `occurred_at`은 이력에 남는다. 여기에 비밀을 넣지 않는다.

### 승인과 철회

WSS에서는 외부 PKI가 발급한 clientAuth 인증서에 인스턴스 고유 URI SAN을 하나만 넣는다. 예를 들어 `spiffe://tongmun.test/tongmun/office-a`와 승인 행의 cert_uri가 정확히 같아야 한다. 해당 URI 발급을 소유자에게만 허용하는 전용 CA를 신뢰한다. 같은 URI를 유지하면 인증서 갱신 후에도 재승인 없이 재접속한다. 지문을 추가 고정하려면 cert_hash를 채우고 갱신 때 관리자가 교체한다. 인증서 분실 시 즉시 승인을 철회하고 새 지문 또는 새 URI로 재승인한다. CA 철회 목록을 실시간 조회하지 않는다.

로컬 WS에서는 인스턴스마다 암호학적 난수 32바이트 이상을 16진수로 표기한 토큰을 권장한다. CA 서명 키와 클라이언트 개인키를 서버에 전달하지 않는다. 토큰 원문과 개인키는 단말의 접근 제한 파일로 관리하고 로그·명령행·저장소에 남기지 않는다. 인증서 지문은 leaf DER의 SHA-256, 토큰 해시는 줄바꿈을 제외한 Bearer 값의 SHA-256이며 모두 소문자 16진수다.

관리자가 별도 DB 권한으로 다음 형식의 매개변수 쿼리를 실행한다. 주제 배열은 정확히 일치하는 문자열만 허용한다. 초기 생성은 관리자 역할로 수행한 뒤 서버를 중지한다. 일반 실행은 별도 역할에 아래 권한만 준다. 승인 행 하나에 토큰과 인증서 신원을 동시에 등록할 수 없다.

```sql
INSERT INTO tongmun.approvals(instance,cert_uri,expires_at,publish,subscribe)
VALUES ($1,$2,$3,$4::text[],$5::text[]);
-- 루프백 전용 계정은 cert_uri 대신 token_hash 사용
UPDATE tongmun.approvals SET revoked_at=clock_timestamp() WHERE instance=$1;
```

| 대상 | 일반 실행 역할의 권한 |
|---|---|
| 스키마 `tongmun` / 시퀀스 | USAGE |
| `approvals` | SELECT. 로그인으로 키를 발급하려면 INSERT, 갱신하려면 UPDATE(`token_hash`, `publish`, `subscribe`, `expires_at`)를 더한다 |
| `registrations` | SELECT, INSERT, UPDATE, DELETE |
| `messages`, `deliveries` | SELECT, INSERT, UPDATE, DELETE. DELETE는 30일이 지난 이력을 지우는 데만 쓴다. 없으면 이력이 쌓이고 1분마다 `WARN`이 남는다 |
| `users` | SELECT. 로그인을 쓰지 않아도 필요하다. 로그인을 쓰면 INSERT, UPDATE를 더한다 |
| `user_mfa` (로그인) | SELECT, INSERT, UPDATE |
| `mfa_backup_codes`, `key_requests` (로그인) | SELECT, INSERT, UPDATE, DELETE |

**주제가 늘어난 새 판은 승인을 먼저 고치고 올린다.** 등록하는 주제 가운데 하나라도 승인에 없으면 등록이 통째로 거절되어 그 토문은 아무것도 주고받지 못한다. 요청 주제와 답 주제는 짝으로 승인한다. 요청을 받는 토문에는 요청 주제의 구독과 답 주제의 발행을, 묻는 쪽에는 그 반대를 넣는다.

재승인은 관리자가 철회 시각도 명시적으로 NULL로 바꾼다. 승인 신원 불일치, 승인 만료·철회 시 연결이 끊긴다. 주제 변경을 포함해 승인 행을 수정하면 기존 연결을 종료한다. 유휴 연결도 0.5초마다 재확인한다. 서버 인증서와 CA 교체 때는 서버를 재시작한다.

#### https 키 바꾸기와 끊기

키는 [로그인 절차](#로그인-절차)로만 발급하고 [갱신](#키-갱신)한다. 영구히 끊을 때는 관리자가 SQL을 쓴다. 키도 승인 목록의 한 행이고 `instance`가 키의 이름이다. 끊은 뒤의 요청은 401이다.

```sql
SELECT instance, publish, subscribe, expires_at, revoked_at FROM tongmun.approvals WHERE instance = $1;
UPDATE tongmun.approvals SET revoked_at = clock_timestamp() WHERE instance = $1;
```

- 기다리던 배달 조회도 곧 401로 끝난다.
- 끊기 전에 접수된 요청은 거두지 않는다. 구독자에게 그대로 배달된다. 업무를 막으려면 받는 토문에서 막는다.
- 행은 지우지 않는다. 기록의 발행자로 남고, 이름도 계속 쓰인 것으로 친다. 영구히 끊은 키는 주인도 갱신하지 못한다. 새 키는 다른 이름으로 받는다.

#### 소유자를 막기

허용 전자우편에서 사람을 빼고 서버를 다시 띄우면 그 사람이 허락한 키가 모두 401이 된다. 키의 소유자는 승인 행의 `owner`이고, 그 사람의 `users.email`을 허용 목록과 견준다. ASCII 대소문자는 가리지 않는다.

| 승인 | 판정 |
|---|---|
| 영구히 끊었다(`revoked_at`) | 401. 허용 목록과 상관없다 |
| 만료됐다(`expires_at`이 됐거나 지났다) | 401. 허용 목록과 상관없다 |
| 소유자가 있고, 로그인이 닫혔거나 이메일이 목록에 없거나 비었다 | 401. 다시 허용하고 다시 띄우면 되살아난다 |
| 소유자가 없다(인증서 신원, 관리자가 적은 토큰) | 허용 목록을 보지 않는다 |

- 승인 행을 바꾸지 않는다. 막기 전에 쌓여 확인하지 않은 배달도 남아, 되살아나면 이어 받는다.
- **막힌 동안 온 메시지는 되살아나도 오지 않는다.** 만료된 이름과 같은 규칙이다. 그동안 그 키의 요청에 온 답도 저장만 된다.
- 막혔는지, 끊겼는지, 만료됐는지는 401로 구별되지 않는다. 관리자는 아래 SQL로 본다.
- `users.email`은 그 사람이 마지막으로 로그인했을 때의 주소다. 구글 계정의 주소가 바뀌었으면 새 주소를 허용 목록에 넣고 그 사람이 한 번 로그인해야 키가 되살아난다. 옛 주소가 목록에 남아 있는 동안은 옛 주소로 판정한다.
- 서버를 여럿 띄웠으면 모두 다시 뜰 때까지 서버마다 답이 다르다.

되살아나지 않게 하려면 소유자의 키를 영구히 끊는다.

```sql
SELECT a.instance, a.publish, a.subscribe, a.revoked_at
FROM tongmun.approvals a JOIN tongmun.users u ON u.id = a.owner WHERE lower(u.email) = lower($1);
UPDATE tongmun.approvals a SET revoked_at = clock_timestamp()
FROM tongmun.users u WHERE u.id = a.owner AND lower(u.email) = lower($1) AND a.revoked_at IS NULL;
```

#### 키의 주제를 관리자가 바꾸기

키는 스스로 등록하지 않으므로 주제를 바꿀 때는 승인과 등록을 함께 고친다.

```sql
BEGIN;
UPDATE tongmun.approvals SET publish=$2::text[], subscribe=$3::text[] WHERE instance=$1;
UPDATE tongmun.registrations SET publish=$2::text[], subscribe=$3::text[] WHERE instance=$1;
COMMIT;
```

#### 로그인 청이 가득 찼을 때

남이 청을 쏟아 로그인이 막히면 관리자가 비운다. 기다리던 정상 청도 함께 사라지므로 다시 청해야 한다.

```sql
DELETE FROM tongmun.key_requests WHERE status = 'pending';
```

### 0.1.1에서 올리기

세 토문을 함께 올릴 때의 순서는 **통문 → [PushMan](https://github.com/tongmun/pushman) → [MDMan](https://github.com/tongmun/mdman)**이다. 새 통문은 옛 토문의 wss 접속을 그대로 받고, MDMan은 PushMan의 저장소에 푸시하기 때문이다. 하나를 올리고 확인한 뒤 다음으로 간다.

1. DB를 백업한다. 파일에는 메시지 원문과 키의 해시가 들어 있으므로 접근을 제한한다.

```sh
(umask 077; kubectl -n postgres exec postgres-0 -- pg_dump -U postgres -Fc tongmun > tongmun-0.1.1.dump)
```

2. 승인 행을 본다. 있던 토문의 승인은 고칠 것이 없다. 이 판은 wss의 등록 주제를 늘리지 않는다. 토문의 새 판이 주제를 늘리면 그 토문을 올리기 전에 승인을 고친다. 승인 행을 고치면 그 토문의 열린 연결이 끊긴다.
3. DB 권한을 본다. 새 판을 처음 띄울 때는 표의 소유자 역할이어야 한다. 로그인의 표 넷과 `approvals`·`messages`의 새 열, 색인을 더한다. 있던 행은 그대로다. `k8s/postgres/README.md`대로 만든 계정은 자기 데이터베이스의 소유자이므로 할 일이 없다. 일반 실행 역할을 따로 쓰면 소유자로 한 번 띄운 뒤 [위 표](#승인과-철회)대로 권한을 더하고 그 역할로 다시 띄운다. `users`의 SELECT가 없으면 wss를 포함한 모든 인증이 실패한다.
4. 되돌릴 때 쓸 지금 이미지의 다이제스트를 적어 둔다.

```sh
kubectl -n tongmun get pods -l app.kubernetes.io/name=tongmun -o jsonpath='{.items[*].status.containerStatuses[0].imageID}{"\n"}'
```

5. [이미지를 만들어 고정하고](#이미지-만들기와-고정) `kubectl diff -k k8s/tongmun`을 본 뒤 올린다. 이미 도는 클러스터에서 바뀌는 것은 다음과 같다.

| 대상 | 바뀌는 것 |
|---|---|
| Service `tongmun` | 0.1.1에서 올리면 그대로다. 30843으로 붙던 토문은 주소도 인증서도 바꾸지 않는다. 앞서 https 포트(30845)를 더해 둔 클러스터라면 그 포트만 없어진다 |
| Service `tongmun-https`, NetworkPolicy `tongmun` | 새로 생긴다. 30845는 열리지 않는다 |
| Deployment `tongmun` | 파드를 새로 띄운다. 새 파드가 준비된 뒤 옛 파드를 내리므로, 새 파드가 뜨지 못하면 옛 파드가 계속 돈다. 옛 파드가 내려갈 때 열린 연결은 한 번 끊긴다 |
| Secret | 바뀌지 않는다. `tongmun-login`은 없어도 뜬다 |

https 문을 클러스터 안에서 쓰려면 서버 인증서의 SAN에 `tongmun-https.tongmun.svc`를 더해 다시 발급하고 `kubectl -n tongmun rollout restart deployment/tongmun`을 한다.

6. 문제가 있으면 [되돌린다](#이미지-만들기와-고정). 처음 고정하는 것이면 4에서 적은 다이제스트를 `digest`에 적는다. **DB는 되돌리지 않는다.** 0.1.1은 더해진 표와 열을 쓰지 않고 그대로 돈다. 백업을 되살리면 그 사이의 메시지를 잃는다. 다만 [보존 기간](#원문과-기록의-보존)이 지나 실패로 끝난 배달이 있으면 0.1.1은 빈 원문을 보내려다 그 토문의 연결을 끊는다. 되돌리기 전에 `DELETE FROM tongmun.deliveries WHERE expired_at IS NOT NULL;`로 치운다. 0.1.1에서는 https 문과 키가 듣지 않고, 새 판에서 접수한 답은 요청한 쪽에 `reply_to` 없이 배달된다. [공용 세션](#공용-세션)이 `reply_to`를 다는 SDK로 만든 토문의 상태 응답은 거절된다.

### 기존 MsgMan에서 이전

1. 기존 `msgman serve`를 중지하고 전용 PostgreSQL 데이터베이스를 백업한다. 기존 데이터베이스 이름과 접속 계정은 그대로 써도 된다.
2. 기존 `msgman` 스키마를 보존하려면 **새 서버를 처음 실행하기 전에** 관리자 권한으로 대상 데이터베이스를 확인한 뒤 `ALTER SCHEMA msgman RENAME TO tongmun;`을 실행한다. 두 이름이 이미 함께 존재하면 중단하고 각각의 데이터부터 확인한다. 새 서버는 이전 스키마를 자동으로 옮기지 않는다.
3. 환경변수 이름을 아래 표대로 바꾼다. 기존 인증서의 URI SAN과 승인 기록은 이름 변경만으로 바꿀 필요가 없다. 서비스 실행 명령은 `tongmun serve`로 바꾼다.

| 이전 설정 | 현재 설정 |
|---|---|
| `MSGMAN_URL` | `TONGMUN_URL` |
| `MSGMAN_TLS_CERT` | `TONGMUN_TLS_CERT` |
| `MSGMAN_TLS_KEY` | `TONGMUN_TLS_KEY` |
| `MSGMAN_CLIENT_CA` | `TONGMUN_CLIENT_CA` |

### 인증과 권한을 나누는 기준

- 서버는 접속할 때 토큰 또는 클라이언트 인증서로 신원을 확인한다. 등록 메시지에 적은 이름만으로 신원을 부여하지 않는다.
- 등록, 발행, 전달, 수신 확인을 허용할지는 [Tangdown 정책](yongol/cli/services/policy/)에서 판정한다. 승인된 연결에도 허용한 주제만 전달한다.
- 토문은 받은 업무를 실행할지 자체 정책으로 결정한다. 서버의 수신 확인은 업무 승인을 뜻하지 않는다.

## Go 클라이언트

Go 1.23 이상에서 사용한다. 이 저장소를 애플리케이션과 같은 상위 폴더에 `tongmun`이라는 이름으로 받아 두었다면 애플리케이션의 Go 모듈 루트에서 다음과 같이 연결한다.

```sh
go mod edit -replace=github.com/tongmun/tongmun/go=../tongmun/go
go get github.com/tongmun/tongmun/go/pkg/tongmun
```

`import "github.com/tongmun/tongmun/go/pkg/tongmun"`으로 가져오면 패키지 이름은 `tongmun`이다. 전송에는 [coder/websocket](https://github.com/coder/websocket)을 쓴다. 운영자가 조직 연결을 선택했을 때만 `Connect`를 호출한다. 로컬 예제의 `token`은 이 인스턴스에 발급한 값이고, `ctx`에는 호출자가 작업에 맞는 기한을 지정한다.

```go
cfg := tongmun.Config{
    URL:       "ws://127.0.0.1:8080/ws",
    Token:     token,
    Instance:  "pushman-office",
    Publish:   []string{"git.uncommitted.detected"},
    Subscribe: []string{"git.status.requested"},
}
c, err := tongmun.Connect(ctx, cfg)
if err != nil {
    return err
}
defer c.Close()

return c.Publish(ctx, tongmun.Message{
    ID:         "evt-1042",
    Topic:      "git.uncommitted.detected",
    OccurredAt: time.Now().UTC(),
    Subject:    "repo-17",
    Payload:    json.RawMessage(`{"idle_seconds":600}`),
})
```

원격에서는 아래처럼 `Connect` 전에 서버 CA와 토문 전용 인증서를 설정한다. WSS는 Bearer 토큰 없이 인증한다. `caPEM`은 신뢰하는 서버 CA의 PEM 바이트다. 인증서·키·토큰을 저장소에 넣지 않는다. CA는 이 연결에서만 신뢰하며 운영체제의 인증서 저장소는 바꾸지 않는다.

```go
roots := x509.NewCertPool()
if !roots.AppendCertsFromPEM(caPEM) {
    return errors.New("서버 CA를 읽지 못했습니다")
}
cert, err := tls.LoadX509KeyPair(certPath, keyPath)
if err != nil {
    return err
}
cfg.URL = "wss://tongmun.example.org:8443/ws"
cfg.Token = ""
cfg.RootCAs = roots
cfg.ClientCertificate = &cert
```

인증서 발급과 갱신은 조직이 쓰는 기존 CA에 맡긴다. 인증서를 교체할 때는 새 키 쌍을 먼저 읽고, 기존 연결을 `Close`한 뒤 새 설정으로 `Connect`를 다시 호출한다. 실행 중인 연결의 인증서는 파일을 교체해도 바뀌지 않는다. 같은 URI SAN을 계속 쓰면 기본적으로 재승인이 필요 없다. 관리자가 지문도 고정했다면 새 인증서 지문을 승인해야 한다.

| 호출 | 의미 |
|---|---|
| `tongmun.Connect(ctx, cfg)` | 인증하고 발행·구독 목록을 등록한 후 클라이언트를 반환한다. |
| `c.Publish(ctx, m)` | 접수 확인을 기다린다. 발행자를 비우면 등록한 인스턴스 이름을 쓴다. |
| `m, err := c.Receive(ctx)` | 배달을 기다린다. 자동으로 수신 확인을 보내지 않는다. |
| `c.Ack(ctx, m)` | 받은 메시지를 안전하게 처리하거나 저장한 뒤 호출한다. |
| `c.Close()` | 등록을 유지한 채 연결만 닫는다. 다시 접속하려면 `Connect`를 새로 호출한다. |
| `c.Disconnect(ctx)` | 등록 해제를 요청하고 응답 성공 여부와 관계없이 연결을 닫는다. |

수신자는 메시지를 다시 받아도 중복 처리하지 않도록 발행자와 메시지 ID를 함께 기록한다. 연결이 끊어졌을 때의 재시도 간격과 업무 상태 보존은 호출자가 맡는다. `Publish`와 `Receive`는 아직 [`reply_to`](#답)를 보내거나 알려 주지 않는다. `reply_to`가 달린 배달은 필드만 빼고 그대로 받는다. [공용 세션](#공용-세션)의 상태 응답에는 SDK가 스스로 단다.

### 공용 세션

업무 한 번의 결과만 알리면 되는 토문은 `Connect` 대신 공용 세션을 쓴다. 연결 설정은 환경변수로만 받는다.

```go
s := tongmun.Start(ctx, "pushman", "sync", func(err error) { log.Print(err) })
defer s.Close()

// 업무를 마친 뒤
s.Report("success", map[string]int64{"pushed": 3, "skipped": 1})
```

| 호출 | 의미 |
|---|---|
| `tongmun.Start(ctx, app, operation, warn)` | 세션을 시작하고 바로 돌아온다. 접속은 뒤에서 한다. `warn`은 `nil`이어도 된다. `ctx`가 끝나면 세션도 끝난다. |
| `s.Report(outcome, counts)` | 최신 결과를 기록하고 바로 돌아온다. `outcome`은 `"success"`나 `"failure"`다. 보내기 전에 다시 부르면 마지막 것만 보낸다. |
| `s.Close()` | 마지막 보고를 최대 3초 기다린 뒤 취소하고 정리를 최대 1초 더 기다린다. 등록은 해제하지 않는다. |

`Report`와 `Close`는 값을 돌려주지 않는다. 접속·전송 실패는 `warn`으로 알린다. 여러 고루틴에서 호출될 수 있으므로 콜백은 동시 호출에 안전하고 신속하게 반환해야 한다. 연결이 끊기면 그 세션은 다시 접속하지 않는다.

| 환경변수 | 쓰임 |
|---|---|
| `TONGMUN_CLIENT_URL` | 접속할 주소. **없으면 세션은 아무 일도 하지 않는다.** 파일을 읽거나 만들지 않고 접속하지 않으며 `warn`도 부르지 않는다. |
| `TONGMUN_CLIENT_INSTANCE` | 인스턴스 식별자 |
| `TONGMUN_CLIENT_TOKEN_FILE` | `ws` 전용. Bearer 토큰이 든 파일의 경로 |
| `TONGMUN_CLIENT_CA_FILE`, `TONGMUN_CLIENT_CERT_FILE`, `TONGMUN_CLIENT_KEY_FILE` | `wss` 전용. 서버 CA, 클라이언트 인증서, 개인 키의 PEM 파일 경로. 셋 다 필요하다. |

- 세션은 이 여섯 변수만 읽는다. 서버가 쓰는 `TONGMUN_URL`과는 서로 영향을 주지 않는다.
- 주소 규칙은 `Connect`와 같다. 원격은 `wss` 상호 TLS만 되고, `ws`는 루프백 IP에만 접속한다.
- 환경변수와 명령행에 토큰이나 키의 값을 넣지 않는다. 파일 경로만 넣는다.

세션은 다음 주제를 등록한다. 관리자는 인스턴스 승인에 이 주제를 넣는다.

| 주제 | 방향 | 때 |
|---|---|---|
| `<instance>.result` | 발행 | `Report`를 부른 뒤 |
| `<instance>.status.requested` | 구독 | 다른 토문이 상태를 물을 때 |
| `<instance>.status` | 발행 | 상태 요청을 받았을 때 |

```json
{"app": "pushman", "operation": "sync", "outcome": "success", "counts": {"pushed": 3, "skipped": 1}}
```

- 상태 응답의 payload에는 요청 메시지의 `id`를 담은 `request_id`가 더 있다. 메시지의 `subject`는 `operation`이다. [`reply_to`](#답)로 요청을 가리키므로 요청한 쪽만 받는다. `reply_to`를 모르는 0.1.1까지의 서버는 이 응답을 거절한다. 세션은 필드를 빼고 다시 보내지 않고 `warn`으로 알린 뒤 요청을 확인하고 계속 돈다. 상태 요청에 답하려면 서버를 먼저 올린다.
- 상태 요청을 받아도 업무를 다시 실행하지 않고 가장 최근 결과만 답한다. 아직 `Report`를 부르지 않았으면 `outcome`은 `"unknown"`, `counts`는 빈 객체다.
- payload에는 고정 이름과 숫자 집계만 담는다. `app`, `operation`, `counts`의 이름은 영문자·숫자·`.`·`_`·`-` 64자 이하여야 하며, 실행 경로·오류 문장·업무 내용은 실을 수 없다.
- `warn`이 받는 오류에는 토큰, 인증서, 파일 경로, 주소, 인스턴스 이름이 없다.

같은 PC의 같은 계정에서 같은 인스턴스로 여러 프로세스가 실행되면 먼저 잠금을 잡은 프로세스만 접속한다. 나머지는 알림 없이 비연결로 동작한다. 잠금 파일은 사용자 캐시 폴더의 `tongmun/` 아래에 인스턴스 이름의 해시로 만들며 내용은 없다. `Close`하거나 프로세스가 끝나면 잠금이 풀리고 파일은 지우지 않는다. Linux와 Windows에서 확인했다.

### 검증 범위

`go/`에서 `go test ./...`를 실행하면 합성 서버로 인증, 인증서 교체 후 재접속, 수신 확인, 통신 중단과 복구, 공용 세션의 등록·결과·상태 응답과 프로세스 간 단일 선점을 검사한다. `go test -race ./...`로 동시 호출도 검사할 수 있다.

별도 격리 환경에서 실제 중개 서버와 PostgreSQL에 연결해 다음 동작을 확인했다. 기본 Go 시험은 외부 서버나 데이터베이스를 사용하지 않는다.

| 조건 | 확인한 결과 |
|---|---|
| 루프백 WS + Bearer, WSS + 클라이언트 인증서 | 등록·발행·구독·수신·해제 성공. 같은 메시지를 재발행해도 중복 처리되지 않았다. |
| ACK 전 연결 종료 | 재접속해 등록하자 같은 메시지가 다시 왔다. ACK를 보내자 다음 메시지가 왔다. |
| 잘못된 로컬 토큰, 신뢰하지 않는 서버 CA, 클라이언트 인증서 누락, 다른 인스턴스의 인증서 | 접속 또는 등록이 거절됐다. |
| 연결 중 인스턴스 승인 철회 | 기존 수신 대기가 오류로 끝나고 재접속도 거절됐다. |

## 메시지 계약 v1

### 접속

| 방식 | 주소 | 허용 범위 |
|---|---|---|
| 평문 | `ws://host:port/ws` | `host`가 `127.0.0.1`, `::1` 같은 루프백 IP일 때만 허용한다. `localhost`를 포함한 이름은 허용하지 않는다. |
| 상호 TLS 1.3 이상 | `wss://host:port/ws` | 서버 인증서와 호스트 이름을 검증한다. 서버는 토문의 클라이언트 인증서와 승인 목록을 확인한다. |

- 어느 방식을 쓸지는 운영자가 설정한 주소로 정한다. **`wss` 접속이나 인증서 검증에 실패해도 `ws`로 바꾸거나 검증을 끄고 다시 시도하지 않는다.**
- **WS에만** WebSocket을 여는 HTTP 요청에 다음 헤더를 넣는다.

```http
Authorization: Bearer <인스턴스별 고유 토큰>
```

- WS 토큰은 인스턴스마다 다르게 발급한다. 주소, 메시지 본문, 로그에 토큰을 적지 않는다.
- WSS에서는 `Authorization`을 보내지 않는다. 서버는 신뢰하는 외부 CA가 발급한 `clientAuth` 인증서를 검증한 뒤 인증서의 단일 URI SAN을 승인 목록과 대조한다. URI는 호스트를 포함하는 절대 URI여야 하며 사용자 정보를 넣지 않는다.
- 가령 `spiffe://tongmun.test/tongmun/office-a`를 승인한 인스턴스가 `office-a`라면 그 인증서로 `office-b`를 등록할 수 없다. URI는 조직에서 정하며 이 값은 시험용 예시다.
- 단말 키를 분실했다면 서버의 승인을 즉시 철회한다. 새 인증서 발급만으로 이전 인증서의 권한이 사라지지는 않는다.
- 권한이 철회되거나 인증이 만료되면 서버가 세션을 닫는다. 새 자격 증명을 받기 전까지 독립 업무만 계속한다.
- 서버는 조용한 연결에 30초마다 핑을 보내고, 75초 동안 아무것도 오지 않으면 끊는다. WebSocket 라이브러리가 퐁을 자동으로 답하게 둔다.

서버가 먼저 닫을 때의 닫기 부호는 다음과 같다. 부호 없이 끊길 수도 있으므로 토문은 모두 끊김으로 다룬다.

| 부호 | 뜻 |
|---|---|
| 1001 | 서버가 끝난다. 처리 중인 요청의 응답은 먼저 보낸다 |
| 1008 | 승인이 끊기거나 만료되거나 바뀌었다. 또는 같은 이름의 새 접속이 왔다 |
| 1009 | 메시지가 1 MiB를 넘었다. `error`는 보내지 않는다 |
| 1011 | 저장소에 닿지 못하는 등 서버 쪽 까닭으로 처리했는지 알릴 수 없다. 다시 접속한다 |

### 메시지 형식

WebSocket 텍스트 메시지 하나에 UTF-8 JSON 객체 하나를 담는다. 메시지는 최대 1 MiB(1,048,576바이트)다. 발행은 구독자에게 갈 `delivery`로 바꾼 크기도 1 MiB 안이어야 한다. `delivery`는 HTML 문자(`<`, `>`, `&`)를 이스케이프하지 않은 JSON으로 잰다. 모든 객체에는 문자열 `type`과 숫자 `version`이 있고, `version`은 `1`이다. 키의 순서는 정하지 않는다. 서버는 `payload`를 발행자가 적은 글자 그대로 배달한다(토큰 사이의 공백만 뺀다). `payload`의 수는 1,000자, 지수는 ±1,000까지다. 넘으면 `요청 형식 오류`다.

| 보내는 쪽 | `type` | 그 밖의 필드 | 성공 응답 |
|---|---|---|---|
| 토문 | `register` | `instance`, `publish`, `subscribe` | `registered` |
| 토문 | `unregister` | `instance` | `unregistered` |
| 토문 | `publish` | `id`, `publisher`, `topic`, `occurred_at`, `subject`, `payload`, 답이면 `reply_to` | `accepted` |
| 토문 | `ack` | `publisher`, `id` | `acked` |
| 서버 | `registered` | `instance` | |
| 서버 | `unregistered` | `instance` | |
| 서버 | `accepted` | `instance`, `publisher`, `id` | |
| 서버 | `delivery` | `publisher`, `id`, `topic`, `occurred_at`, `subject`, `payload`, 답이면 `reply_to` | 토문이 `ack`를 보낸다 |
| 서버 | `acked` | `publisher`, `id` | |
| 서버 | `error` | `code` | |

| 필드 | 뜻 |
|---|---|
| `instance` | 토문 인스턴스의 식별자. 같은 프로그램으로 여러 대상을 관리하면 인스턴스를 구분한다. |
| `publish`, `subscribe` | 발행할 주제와 구독할 주제의 문자열 배열. 없으면 빈 배열을 보낸다. |
| `publisher` | 메시지를 발행한 인스턴스의 식별자 |
| `id` | 발행자가 메시지에 붙인 식별자. `publisher`와 `id`를 함께 써서 메시지를 구분한다. |
| `topic` | 메시지의 주제 |
| `occurred_at` | 사건이 일어난 시각. 시간대를 포함하는 RFC 3339 문자열 |
| `subject` | 사건의 대상 |
| `payload` | 주제에 따른 업무 자료를 담은 JSON 객체 |
| `reply_to` | 이 메시지가 답하는 메시지. `{"publisher": "...", "id": "..."}`. 답이 아니면 필드를 넣지 않는다 |
| `code` | 거절 사유를 나타내는 문자열 |

### 등록과 해제

접속한 토문은 먼저 `register`를 보낸다. `registered`를 받은 뒤에 발행하고 배달을 받는다.

```json
{"type": "register", "version": 1, "instance": "pushman-office", "publish": ["git.uncommitted.detected", "git.uncommitted.resolved"], "subscribe": ["git.status.requested"]}
```

```json
{"type": "registered", "version": 1, "instance": "pushman-office"}
```

인스턴스마다 연결 하나를 사용한다. 같은 인스턴스가 다시 등록하면 기존 발행·구독 목록을 새 목록으로 바꾼다. 연결 해제는 `unregister`로 요청한다.

```json
{"type": "unregister", "version": 1, "instance": "pushman-office"}
```

```json
{"type": "unregistered", "version": 1, "instance": "pushman-office"}
```

운영자가 연결을 해제하면 응답을 받지 못해도 토문은 송수신을 멈추고 독립 운용으로 돌아간다. 이때 서버 쪽의 해제 여부는 미확인으로 남긴다.

### 발행

```json
{
  "type": "publish",
  "version": 1,
  "id": "evt-1042",
  "publisher": "pushman-office",
  "topic": "git.uncommitted.detected",
  "occurred_at": "2026-12-24T09:10:00+09:00",
  "subject": "repo-17",
  "payload": {"idle_seconds": 600}
}
```

```json
{"type": "accepted", "version": 1, "instance": "pushman-office", "publisher": "pushman-office", "id": "evt-1042"}
```

`accepted`는 서버가 메시지와 구독자별 전달 기록을 저장했다는 뜻이다. 구독자가 받았거나 업무를 끝냈다는 뜻은 아니다. `accepted`를 받지 못한 메시지는 시각을 포함한 원래 내용 그대로 같은 `id`로 다시 보낸다. 같은 발행자가 같은 `id`로 내용을 바꿔 보내면 거절된다. 새 사건에는 새 `id`를 붙인다.

### 배달과 수신 확인

```json
{
  "type": "delivery",
  "version": 1,
  "publisher": "taskman-main",
  "id": "req-88",
  "topic": "git.status.requested",
  "occurred_at": "2026-12-24T09:12:00+09:00",
  "subject": "repo-17",
  "payload": {}
}
```

```json
{"type": "ack", "version": 1, "publisher": "taskman-main", "id": "req-88"}
```

```json
{"type": "acked", "version": 1, "publisher": "taskman-main", "id": "req-88"}
```

- 서버는 연결마다 미확인 배달을 한 건만 유지한다. `ack`의 `publisher`와 `id`는 원 발행자가 보낸 값이다. 서버는 `acked`를 보낸 뒤 다음 메시지를 배달한다.
- **메시지를 처리했거나 나중에 처리할 수 있도록 저장한 뒤에 `ack`를 보낸다.** 먼저 보내면 그 직후 중단됐을 때 메시지를 잃는다.
- 같은 메시지가 다시 올 수 있다. `publisher`와 `id`가 같으면 업무를 반복하지 않고 `ack`만 다시 보낸다.
- `ack`는 받았다는 확인이다. 요청을 수행할지는 받은 토문이 자신의 정책으로 판단하고, 업무 결과는 새 메시지로 발행한다.

### 답

요청 하나에 대한 답은 새 메시지로 발행하고, `reply_to`에 요청의 `publisher`와 `id`를 적는다.

```json
{
  "type": "publish",
  "version": 1,
  "id": "status-req-88",
  "publisher": "pushman-office",
  "topic": "pushman-office.status",
  "occurred_at": "2026-12-24T09:12:03+09:00",
  "subject": "sync",
  "payload": {"app": "pushman", "operation": "sync", "outcome": "success", "counts": {"pushed": 3}, "request_id": "req-88"},
  "reply_to": {"publisher": "taskman-main", "id": "req-88"}
}
```

- **답은 요청한 쪽에만 간다.** 같은 주제를 구독한 다른 토문과 키에는 전달 기록도 만들지 않는다.
- 답은 그 요청을 통문에서 배달받은 인스턴스만 낼 수 있다. 답 주제를 발행할 권한과 등록도 있어야 한다. 답할 때 그 요청의 주제를 받을 승인도 살아 있어야 한다. 받은 뒤에 승인에서 주제를 빼면 이미 접수된 답의 재전송까지 거절된다. 요청을 접수한 지 30일이 지나면 새 답은 받지 않는다. 구독 등록만 바뀐 것은 막지 않는다. 요청이 없거나, 배달받은 적이 없거나, 승인을 잃었거나, 30일이 지났으면 `답할 요청 없음`으로 거절하고 저장하지 않는다. 어느 쪽인지는 알려 주지 않는다.
- 요청한 쪽은 답 주제를 받을 권한과 구독이 **답이 접수될 때** 있어야 한다. 없으면 답은 `accepted`로 저장되지만 아무에게도 가지 않고, 나중에 구독해도 오지 않는다. 요청하기 전에 답 주제를 등록한다.
- `reply_to`도 발행 내용이다. 같은 `id`로 `reply_to`만 바꿔 다시 보내면 거절된다.
- 답의 `id`는 요청의 `publisher`와 `id`에서 정해지는 값으로 만든다. `occurred_at`과 payload까지 정해 저장한 뒤 발행하고, 다시 보낼 때는 저장한 것을 그대로 보낸다. 다시 계산해 내용이 달라지면 거절된다.
- 답이 아니면 필드를 넣지 않는다. `null`은 거절된다. `reply_to`를 모르는 0.1.1까지의 서버는 이 필드가 든 발행을 거절한다.

### 거절

```json
{"type": "error", "version": 1, "code": "<거절 사유>"}
```

`error`에는 어떤 요청을 거절했는지 적는 필드가 없다. 아래 순서 규칙에 따라 응답을 기다리던 요청의 결과로 본다. 거절해도 연결은 유지한다. 같은 판정의 https `code`를 함께 적는다. 새 `code`가 늘 수 있으므로 모르는 값은 거절로만 다룬다.

| wss `code` | https `code` | 상태 | 뜻 |
|---|---|---|---|
| `요청 형식 오류` | `bad_request` | 400 | 형식이 맞지 않는다. wss에서는 모르는 버전과 종류, 바이너리, 배달로 바꾼 크기가 1 MiB를 넘는 발행도 여기 든다 |
| `인증 안 됨` | `unauthorized` | 401 | 승인이나 키가 없거나, 끊겼거나, 만료됐거나, 키의 소유자가 막혔다 |
| `본인 아님` | | | 자기 이름이 아닌 이름으로 등록·해제·발행했다 |
| `발행 주제 권한 없음` | | | 허락되지 않은 발행 주제를 등록했다. 등록 전체가 거절된다 |
| `구독 주제 권한 없음` | | | 허락되지 않은 구독 주제를 등록했다. 등록 전체가 거절된다 |
| `등록 전 요청` | `not_registered` | 403 | 등록하지 않았다 |
| `등록 안 된 발행 주제` | `topic_not_registered` | 403 | 등록하지 않은 주제로 발행했다. 키에 허락되지 않은 주제도 보통 이것이다 |
| `허용 안 된 발행 주제` | `topic_not_allowed` | 403 | 등록한 뒤 허락이 없어진 주제로 발행했다 |
| `답할 요청 없음` | `reply_not_allowed` | 403 | 배달받은 요청이 아니거나, 그 주제를 받을 승인을 잃었거나, 요청의 이력 기간이 끝나 답할 수 없다 |
| `발행 내용 충돌` | `message_conflict` | 409 | 같은 발행자와 `id`로 다른 내용을 이미 발행했다. 발행한 지 7일이 지나 내용을 견줄 수 없을 때도 이것이다 |
| `확인할 배달 없음` | `delivery_not_found` | 404 | 이 이름이 받은 적 없는 배달이거나, 확인하지 않은 채 7일이 지나 실패로 끝난 배달이다 |

Go SDK는 이 표의 wss `code`와 `버전 다름`, `모르는 종류`를 오류에 그대로 적고, 모르는 문장은 `(숨김)`으로 적는다.

### 순서

- **요청은 한 번에 하나씩 보낸다.** `register`, `unregister`, `publish`, `ack`를 보낸 토문은 그 응답이나 `error`를 받은 뒤에 다음 요청을 보낸다.
- 등록에 성공한 뒤에는 요청과 응답 사이에 `delivery`가 도착할 수 있다. 이를 응답으로 여기지 말고 따로 보관한 뒤 응답을 계속 기다린다. 보관한 배달의 `ack`는 그 응답을 받은 다음에 보낸다.

```text
토문                               서버
  │── publish evt-1042 ────────────▶│
  │◀──────────── delivery req-88 ───│   응답보다 먼저 도착한 배달
  │◀─────────── accepted evt-1042 ──│
  │── ack req-88 ──────────────────▶│
  │◀────────────── acked req-88 ────│
```

### 연결이 끊겼을 때

- 끊긴 연결의 등록 상태를 이어 쓰지 않는다. 새로 접속해 인증하고 `register`부터 다시 보낸다.
- 서버는 `ack`를 받지 못한 메시지를 재등록 후 다시 배달한다. 접수한 지 7일이 지난 것은 [실패로 끝나](#원문과-기록의-보존) 다시 오지 않는다.
- 응답을 받지 못한 `publish`는 접수 여부를 알 수 없다. 재등록한 뒤 같은 `id`로 다시 보낸다.
- 연결이 끊겨도 토문의 자체 업무는 계속한다. 외부 판단이 필요한 과업만 보류한다.

연결이 살아 있는지와 업무가 정상인지는 따로 확인한다.

### 메시지 계약 v1에서 통일하지 않은 항목

| 항목 | 정할 것 |
|---|---|
| 인증 실패 | WebSocket을 열기 전에 거절할 때의 HTTP 상태 코드. 지금 서버는 승인되지 않았으면 401, `Origin`이 있으면 403이나 404, 경로가 `/ws`가 아니면 404, WebSocket 요청이 아니면 426, 받을 수 있는 연결을 넘으면 503이다 |
| 재접속 | 토문이 스스로 다시 접속할지, 접속 간격과 응답 제한 시간 |
| 설정 | 각 토문의 연결 명령과 설정 방식. Go 공용 세션은 위 환경변수를 사용한다. |

## https 문

붙어 있지 않고 한 번 묻고 끊는 참가자의 문이다. 이 절이 규격의 원본이다.

### 주소와 본문

- 주소는 `https://이름[:포트]`다. 평문 http는 없다. 규격의 경로는 모두 `/v1/`로 시작한다.
- 본문은 UTF-8 JSON 객체 하나다. 요청 본문은 1 MiB(1,048,576바이트)까지고, 넘으면 413이다. 발행은 [wss의 `delivery`로 바꾼 크기](#메시지-형식)가 1 MiB를 넘어도 413이다. 키의 이름과 `type`, `version`이 더해지므로 본문은 1 MiB보다 조금 작아야 한다. 큰 내용(파일)을 싣는 길은 없다.
- 응답을 다른 주소로 옮기지 않는다(3xx 없음). 클라이언트는 옮겨 가라는 응답을 따라가지 않는다.

| 요청 | 키 | 하는 일 | 성공(200)의 본문 |
|---|---|---|---|
| `POST /v1/login/requests` | 없이 | 키 발급을 청한다 | `request_id`, `user_code`, `verification_url`, `expires_at`, `interval` |
| `POST /v1/login/poll` | 없이 | 청이 허락됐는지 묻는다 | `status`, `name` |
| `GET /v1/whoami` | 필요 | 키의 이름과 허락된 주제를 묻는다 | `name`, `publish`, `subscribe`, 시한이 있으면 `expires_at` |
| `POST /v1/messages` | 필요 | 메시지 하나를 발행한다 | `status`(`accepted`), `publisher`, `id` |
| `GET /v1/deliveries` | 필요 | 확인하지 않은 배달을 받아 간다 | `deliveries` 배열 |
| `POST /v1/deliveries/ack` | 필요 | 배달 하나의 수신을 확인한다 | `status`(`acked`), `publisher`, `id` |

이름과 식별자(`name`, `publisher`, `id`, `topic`, `subject`)는 앞뒤 공백, 줄바꿈, NUL이 없는 1~256바이트 문자열이다.

### 키

- 꼴: `tmk1_` + 난수 32바이트의 base64url(채움 문자 없이 43자). 모두 48자다. 접두어 `tmk1_`는 비밀 감지기가 알아보라고 고정했다.
- 키는 쓰는 쪽마다 하나씩 따로 받는다. 키마다 이름, 발행할 수 있는 주제, 받을 수 있는 주제가 있다.
- 키의 이름이 발행자다. 통문 기록에서 키마다 갈려 보인다.
- 통문은 키 문자열 전체(`tmk1_` 포함)의 SHA-256(소문자 16진수)만 갖는다. 키 원문은 발급 때도 통문에 가지 않는다.
- 끊은 키, 만료된 키, [소유자가 막힌](#소유자를-막기) 키는 401이다. 만료 시각이 되는 순간부터 막히고, 기다리던 배달 조회도 곧 401로 끝난다. 지금은 로그인으로 받은 키에 시한을 두지 않는다.
- 이 키로는 wss 문에 연결할 수 없다.

```http
Authorization: Bearer tmk1_…
```

### 로그인 절차

키를 받는 절차다. 프론티어가 명령을 띄워도 키를 볼 일이 없다.

| 단계 | 누가 | 하는 일 |
|---|---|---|
| 1 | 명령(`tongctl login`) | 키를 만든다. 키의 해시, 이름, 청하는 주제를 `POST /v1/login/requests`로 보낸다. |
| 2 | 통문 | 청을 저장하고 `request_id`, 확인 코드 `user_code`, 사람이 열 주소 `verification_url`, 끝나는 시각 `expires_at`을 돌려준다. |
| 3 | 명령 | 주소와 확인 코드를 화면에 낸다. `POST /v1/login/poll`로 `interval`초마다 묻는다. |
| 4 | 사람 | 브라우저로 주소를 연다. 구글 로그인과 2단계 인증(TOTP)을 한다. 화면의 확인 코드, 키 이름, 주제를 보고 허락하거나 거절한다. |
| 5 | 통문 | 허락이면 그 해시를 그 이름의 키로 등록한다. 그 뒤의 `poll`에 `approved`로 답한다. |
| 6 | 명령 | `approved`를 받으면 키를 키 파일에 쓴다. `denied`, `expired`면 키를 버린다. |

```json
{"name": "desk-a", "publish": ["pushman-office.status.requested"], "subscribe": ["pushman-office.status"], "key_hash": "<키의 SHA-256, 소문자 16진수 64자>"}
```

```json
{"request_id": "<청한 명령만 아는 값>", "user_code": "<확인 코드>", "verification_url": "https://…", "expires_at": "2026-12-25T09:10:00Z", "interval": 3}
```

- `publish`와 `subscribe`는 겹치지 않는 주제의 배열이고 각각 64개까지다. 없으면 빈 배열을 보낸다. 로그인 작업의 본문은 64 KiB까지다.
- 청은 10분 뒤에 끝난다. `poll`의 본문은 `{"request_id": "..."}`다. `request_id`는 청한 명령만 알아야 하므로 주소에 싣지 않는다. `status`는 `pending`, `approved`, `denied`, `expired` 가운데 하나다.
- 아직 정하지 않은 청은 모두 1,000개까지 받는다. 차면 새 청은 503이고, 청이 끝나면(10분) 자리가 난다.
- 사람이 허락하기 전에는 아무 권한도 생기지 않는다. 화면의 확인 코드가 명령이 보여 준 것과 다르면 거절한다.
- 이름은 처음 쓰는 것이거나 [자기 키의 이름](#키-갱신)이어야 한다. 남의 이름, 소유자가 없는 이름, 영구히 끊은 이름이면 화면에 알린 뒤 청은 `denied`로 끝난다.
- 화면 없는 터미널에서도 된다. 사람은 아무 기기의 브라우저로 주소를 열면 된다.
- `verification_url`은 이 문과 같은 주소(스킴, 호스트, 포트)다. 클라이언트는 다르면 화면에 내지 않고 끝낸다.

### 키 갱신

키를 바꾸거나, 주제를 바꾸거나, 만료된 키를 되살릴 때는 **같은 이름으로 로그인 절차를 다시 한다.** 그 이름의 소유자가 2단계 인증을 하고 허락하면 새 키로 바뀐다.

- 옛 키는 그 순간부터 401이다. 만료는 새로 정해진다.
- 주제는 새 청의 것으로 통째로 바뀐다. 더하는 것이 아니므로 계속 쓸 주제도 다시 적는다.
- 확인하지 않은 배달은 이름에 쌓여 있으므로 새 키가 이어받는다. 옛 키가 받은 요청에 답하고 확인할 수 있다. 구독에서 뺀 주제의 배달은 나오지 않고, 나중에 그 주제를 다시 넣으면 나온다.
- 영구히 끊은 이름은 갱신할 수 없다. 만료된 이름은 갱신할 수 있다.
- 같은 이름의 청 여럿을 차례로 허락하면 마지막에 허락한 키만 산다.
- 허락한 뒤 명령이 키를 저장하지 못했으면 옛 키도 새 키도 쓸 수 없다. 로그인을 다시 한다.

### 발행

```json
{
  "id": "req-1",
  "topic": "pushman-office.status.requested",
  "occurred_at": "2026-12-25T09:12:00+09:00",
  "subject": "sync",
  "payload": {}
}
```

```json
{"status": "accepted", "publisher": "desk-a", "id": "req-1"}
```

- 필드는 wss의 `publish`와 같고 `type`, `version`, `publisher`가 없다. 답이면 [`reply_to`](#답)를 더한다.
- 7일 안에 같은 `id`로 같은 내용(`topic`, `occurred_at`, `subject`, `payload`, `reply_to`)을 다시 보내면 `accepted`로 답하고 더 만들지 않는다. 다른 내용이면 409다. 응답을 받지 못했으면 같은 내용 그대로 다시 보낸다.

### 받아 가기와 수신 확인

`GET /v1/deliveries`는 이 키 앞으로 쌓인, 아직 확인하지 않은 배달을 오래된 것부터 준다. 배달의 필드는 wss의 `delivery`와 같고 `type`과 `version`이 없다.

| 질의 | 값 | 뜻 |
|---|---|---|
| `limit` | 1~100, 기본 1 | 한 번에 받을 수 |
| `wait` | 0~30, 기본 0 | 쌓인 것이 없을 때 기다릴 초. 지나면 빈 배열로 답한다. 더 기다리려면 다시 묻는다 |
| `reply_to_id` | 1~256바이트 | 이 키가 발행한 그 메시지를 `reply_to`로 가리키는 배달만 받는다 |

```json
{"publisher": "pushman-office", "id": "<받은 배달의 id>"}
```

```json
{"status": "acked", "publisher": "pushman-office", "id": "<받은 배달의 id>"}
```

- 키는 발급될 때부터 받을 주제를 구독한 것으로 친다. 붙어 있지 않은 동안의 메시지도 쌓인다. 받을 주제에 없는 답은 쌓이지 않고 나중에도 받을 수 없으므로, 키를 청할 때 답 주제를 `subscribe`에 넣는다.
- 답은 요청을 발행한 키에만 온다. 그 요청의 답만 보려면 `reply_to_id`에 요청의 `id`를 준다. `reply_to`를 달지 않은 응답(Go SDK 0.1.1까지가 내는 상태 응답 등)은 여기에 걸리지 않는다.
- 쌓인 것이 없어 기다리는 조회는 키마다 16개, 서버 하나에 모두 128개까지다. 넘으면 기다리지 않고 429다. 쌓인 것이 있거나 `wait`가 0이면 이 상한에 걸리지 않는다.
- 응답 하나의 배달은 모두 합쳐 2 MiB 안에서 끊는다. 쌓인 것이 있으면 적어도 한 건은 준다. `limit`보다 적게 와도 더 있을 수 있다.
- 받은 배달은 처리했거나 저장한 뒤 `POST /v1/deliveries/ack`로 확인한다. 확인 전에 다시 물으면 같은 배달이 다시 나온다. `publisher`와 `id`로 중복을 가린다.
- 이미 확인한 배달을 다시 확인해도 `acked`다. 이 키가 받은 적 없는 배달과 [7일이 지나 실패로 끝난 배달](#원문과-기록의-보존)은 404다.

### https의 거절

본문은 `{"code": "...", "error": "..."}`다. `code`는 기계가 읽는 사유(공백 없는 64자 이하), `error`는 사람이 읽는 설명이다. 키나 비밀 값을 담지 않는다. 메시지 작업의 `code`는 위 [거절](#거절) 표에 있고, 아래는 그 밖의 것까지 상태별로 묶은 것이다.

| 상태 | 뜻 | `code` |
|---|---|---|
| 400 | 요청의 형식이 맞지 않는다. | `bad_request`, 없음 |
| 401 | 키가 없거나, 끊겼거나, 만료됐거나, 소유자가 막혔다. 어느 쪽인지는 알려 주지 않는다. | `unauthorized` |
| 403 | 이 키에 허락되지 않은 주제나 답이다. | `not_registered`, `topic_not_registered`, `topic_not_allowed`, `reply_not_allowed` |
| 404 | 그런 청이나 배달이 없다. | `not_found`, `delivery_not_found` |
| 409 | 같은 식별자로 다른 내용을 이미 발행했다. | `message_conflict` |
| 413 | 본문이나 배달로 바꾼 크기가 1 MiB(로그인 작업은 본문 64 KiB)를 넘는다. | `payload_too_large`, 없음 |
| 429 | 요청이 너무 잦거나, 동시에 기다리는 배달 조회가 너무 많다. | `rate_limit_exceeded` |
| 503 | 로그인이 설정되지 않았거나, 기다리는 로그인 청이 너무 많거나, 저장소에 닿지 못했거나, 큰 본문이 몰렸다. | `service_unavailable`, `unavailable` |

- 형식 검사에 걸린 400과 본문이 한도를 넘은 413에는 `code`가 없을 수 있다. 상태로 가린다.
- 키 확인을 먼저 한다. 키가 틀리면 본문의 형식이나 크기와 상관없이 401이다.
- 발행이 503이면 접수됐는지 알 수 없다. 같은 `id`와 내용으로 다시 보낸다.

## `tongmun check` · 보류

**구현과 판정 기준 확정을 보류했다.** 다시 시작할 때도 다음 방침은 유지한다.

- `yongol/cli/api/opencli.yaml` 하나만 읽는다. OpenCLI 문법과 명세 사이의 대조는 `yongl check`가 맡는다.
- 대상 토문을 실행하지 않는다. 위 메시지 계약대로 동작하는지는 이 검사로 알 수 없다.
- 중개 서버 자체는 검사 대상에서 제외한다.

예전 안의 `connect`가 중개 서버 실행 파일 경로를 받는다는 제약과 `send`가 표준입력으로 메시지를 받는다는 제약은 폐기했다. 명령별 인자와 옵션 제약은 WebSocket 연결 설정 방법을 정한 뒤 다시 정한다.

업무 수행 절차안인 `next`, `submit`, `verify`도 보류했으며 이 저장소의 명세에 넣지 않았다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/manifest.yaml` | 프로젝트 이름, 버전, 생성 대상 |
| `yongol/cli/features.yaml` | 기능과 작업 목록 |
| `yongol/cli/api/opencli.yaml` | `tongmun serve`와 `tongmun check`의 명령 명세와 도움말 |
| `yongol/cli/api/openapi.yaml` | https 문의 명세 |
| `yongol/cli/api/asyncapi.yaml` | wss 문의 명세. 소켓을 다루는 서버 코드를 여기서 생성한다 |
| `yongol/cli/services/login/`, `yongol/cli/custom/pkg/login/` | 로그인 업무와 화면 |
| `yongol/dbs/main/` | 표와 질의 |
| `yongol/cli/services/message/` | 중개 서버 실행(`Serve`), wss로 온 등록·해제·발행·수신 확인, https의 메시지 작업 |
| `yongol/cli/services/policy/` | 접속·등록·발행·전달·보존 정책 |
| `yongol/cli/custom/pkg/broker/` | 두 문이 함께 쓰는 승인·저장·배달, wss 연결의 상태, 서버 시험 |
| `go/pkg/tongmun/` | 독립 Go SDK와 합성 서버 시험. 모듈 루트는 `go/`다. `session.go`는 공용 세션, `lock_*.go`는 운영체제별 파일 잠금 |
| `yongol/cli/services/app/Check.md` | `tongmun check`의 업무 명세(Tangdown) |

## 라이선스

통문의 서버 명세와 구현, Go SDK는 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일을 배포할 때는 실제 빌드에 포함된 모듈의 고지도 함께 확인한다.
