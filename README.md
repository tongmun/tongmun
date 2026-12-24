# 통문(Tongmun)

통문(通文, Tongmun)은 토문들의 업무 메시지를 중개하는 용골 기반 서버와 Go 클라이언트를 제공한다. 토문은 하나의 목표를 지속적으로 책임지고, 필요한 기능을 어떤 순서로 쓸지 결정하는 프로그램이다.

| 목적 | 시작점 |
|---|---|
| 중개 서버를 직접 운영한다 | [서버 빌드와 실행](#중개-서버-실행) · [승인과 철회](#승인과-철회) |
| Go 프로그램에서 결과를 보고하고 상태 요청에 답한다 | [공용 세션](#공용-세션) |
| 직접 발행·구독하고 수신 확인 시점을 제어한다 | [Go 클라이언트](#go-클라이언트) · [언어 독립 메시지 계약 v1](#메시지-계약-v1) |

현재 실행 가능한 업무는 `tongmun serve`다. `tongmun check`는 명세만 있으며 실행하면 미구현 오류로 종료한다. 업무 배정·제출·검증은 보류 중이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 독립 운용과 연결

**토문은 독립 운용이 기본이다.** 설치만으로 중개 서버를 찾거나 접속하지 않는다. 운영자가 연결을 명시적으로 설정한 토문만 서버에 접속한다.

`tongmun serve`는 PostgreSQL에 발행 원문과 구독자별 전달·수신 확인 기록을 보존한다. 토문이 WebSocket으로 먼저 접속하고, 같은 연결로 메시지를 보내고 받는다. 토문은 수신 포트를 열지 않으며 서로의 실행 파일을 호출하거나 실행 경로를 등록하지 않는다.

계약은 WebSocket과 JSON만 전제로 한다. 어떤 언어로 만든 토문이든 이 문서대로 주고받으면 참여할 수 있다. 서버와 SDK는 별도 Go 모듈로 빌드하며 서로의 코드를 가져오지 않는다.

## 중개 서버 실행

[용골 CLI](https://github.com/park-jun-woo/yongol)의 설치 안내에 따라 `yongl`과 로컬 Tangine 의존성을 준비한다. 서버를 실행하려면 별도로 PostgreSQL 데이터베이스가 필요하다. SDK만 사용할 때는 서버를 빌드할 필요가 없다.

다음 명령은 저장소 루트에서 실행한다. 생성 대상 `artifacts`는 비워 둔다. 용골이 만드는 `go.mod`에 로컬 모듈 경로가 들어갈 수 있으므로 작업 환경을 옮기면 다시 생성한다. 빌드 확인 환경은 용골 1.0.2와 Go 1.27.5다.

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

서버의 수신 주소는 IP와 포트, `/ws` 경로를 지정한다. 예시의 루프백 주소는 같은 컴퓨터에서만 접근할 수 있다. 원격 접속을 받으려면 수신 IP를 바꾸고 클라이언트가 접속할 DNS 이름이나 IP가 서버 인증서의 SAN에 있는지 확인한다. 원격은 TLS 1.3 상호 인증을 사용한다. 서버는 전용 CA의 클라이언트 인증 체인과 승인한 URI SAN을 검사한다. WSS에서는 Bearer를 보내면 거부한다. 클라이언트도 서버 인증서의 신뢰 체인과 접속 대상 이름을 검증해야 한다. 실패해도 평문으로 재시도하지 않는다. 같은 PC에서만 명시적으로 TONGMUN_URL=ws://127.0.0.1:8080/ws를 지정할 수 있다. 이 경우 인증서 없이 Bearer 토큰으로만 인증하므로 별도 시험용 DB를 권장한다.

### Kubernetes에 올리기

매니페스트는 표준 자원만 쓴다. 명령은 저장소 루트에서 실행한다. 비밀 값은 매니페스트에 없고 아래 절차로 Secret에 한 번만 넣는다.

| 경로 | 내용 |
|---|---|
| `Dockerfile` | 서버 이미지. 미리 빌드한 정적 실행 파일을 담고 루트가 아닌 사용자(65532)로 돈다 |
| `k8s/postgres/` | 토문들이 함께 쓰는 PostgreSQL. 올리는 법과 토문별 데이터베이스·계정 만드는 법은 [k8s/postgres/README.md](k8s/postgres/README.md) |
| `k8s/tongmun/` | 통문 서버. 네임스페이스 `tongmun`, Deployment, Service(NodePort 30843) |
| `k8s/registry/` | 개발용 클러스터 안 이미지 저장소(`localhost:30500`). 바깥 저장소를 쓰면 필요 없다 |

1. 이미지를 만들어 클러스터가 받을 수 있는 저장소에 올린다. 다른 저장소를 쓰면 `k8s/tongmun/kustomization.yaml`의 `images`를 고친다.

```sh
yongl gen yongol artifacts
(cd artifacts/backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o tongmun ./cmd/tongmun)
kubectl apply -f k8s/registry/registry.yaml
docker build -t localhost:30500/tongmun:0.1.1 .
docker push localhost:30500/tongmun:0.1.1
```

2. [k8s/postgres/README.md](k8s/postgres/README.md)대로 PostgreSQL을 올리고, `kubectl apply -f k8s/tongmun/namespace.yaml` 뒤에 통문의 데이터베이스·계정·Secret `tongmun-db`를 만든다.
3. 서버 인증서와 토문 인증서용 CA를 준비해 Secret `tongmun-tls`에 넣는다. 서버 인증서의 SAN에는 토문이 접속할 이름과 IP(클러스터 안은 `tongmun.tongmun.svc`, 밖은 노드 주소)가 있어야 한다. CA의 개인 키는 이 Secret에 넣지 않는다.

```sh
kubectl -n tongmun create secret generic tongmun-tls --from-file=tls.crt=server.crt --from-file=tls.key=server.key --from-file=client-ca.crt=client-ca.crt
```

4. 서버를 올린다. 첫 실행 때 `tongmun` 스키마를 만든다.

```sh
kubectl apply -k k8s/tongmun
kubectl -n tongmun rollout status deployment/tongmun
```

5. 토문을 승인한다. 아래 [승인과 철회](#승인과-철회)의 SQL을 관리자로 실행한다.

```sh
kubectl -n postgres exec -it postgres-0 -- psql -U postgres -d tongmun
```

파드 안에서는 루프백이 아니므로 평문 `ws`를 쓸 수 없고 `wss` 상호 TLS만 쓴다. 클러스터 안의 토문은 `wss://tongmun.tongmun.svc:8443/ws`로, 밖의 토문은 `wss://<노드 주소>:30843/ws`로 접속한다. 생사 확인은 포트가 열렸는지만 본다(TCP). 서버에 상태 확인용 접점이 없기 때문이다.

### 승인과 철회

WSS에서는 외부 PKI가 발급한 clientAuth 인증서에 인스턴스 고유 URI SAN을 하나만 넣는다. 예를 들어 `spiffe://tongmun.test/tongmun/office-a`와 승인 행의 cert_uri가 정확히 같아야 한다. 해당 URI 발급을 소유자에게만 허용하는 전용 CA를 신뢰한다. 같은 URI를 유지하면 인증서 갱신 후에도 재승인 없이 재접속한다. 지문을 추가 고정하려면 cert_hash를 채우고 갱신 때 관리자가 교체한다. 인증서 분실 시 즉시 승인을 철회하고 새 지문 또는 새 URI로 재승인한다. CA 철회 목록을 실시간 조회하지 않는다.

로컬 WS에서는 인스턴스마다 암호학적 난수 32바이트 이상을 16진수로 표기한 토큰을 권장한다. CA 서명 키와 클라이언트 개인키를 서버에 전달하지 않는다. 토큰 원문과 개인키는 단말의 접근 제한 파일로 관리하고 로그·명령행·저장소에 남기지 않는다. 인증서 지문은 leaf DER의 SHA-256, 토큰 해시는 줄바꿈을 제외한 Bearer 값의 SHA-256이며 모두 소문자 16진수다.

관리자가 별도 DB 권한으로 다음 형식의 매개변수 쿼리를 실행한다. 주제 배열은 정확히 일치하는 문자열만 허용한다. 초기 생성은 관리자 역할로 수행한 뒤 서버를 중지한다. 일반 실행은 별도 역할에 스키마 USAGE, 승인 목록 SELECT, 나머지 세 테이블 SELECT·INSERT·UPDATE, 등록 테이블 DELETE, 시퀀스 USAGE만 부여한다. 승인 행 하나에 토큰과 인증서 신원을 동시에 등록할 수 없다.

```sql
INSERT INTO tongmun.approvals(instance,cert_uri,expires_at,publish,subscribe)
VALUES ($1,$2,$3,$4::text[],$5::text[]);
-- 루프백 전용 계정은 cert_uri 대신 token_hash 사용
UPDATE tongmun.approvals SET revoked_at=clock_timestamp() WHERE instance=$1;
```

재승인은 관리자가 철회 시각도 명시적으로 NULL로 바꾼다. 승인 신원 불일치, 승인 만료·철회 시 연결이 끊긴다. 주제 변경을 포함해 승인 행을 수정하면 기존 연결을 종료한다. 유휴 연결도 0.5초마다 재확인한다. 서버 인증서와 CA 교체 때는 서버를 재시작한다.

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
go mod edit -replace=github.com/tangine/tongmun/go=../tongmun/go
go get github.com/tangine/tongmun/go/pkg/tongmun
```

`import "github.com/tangine/tongmun/go/pkg/tongmun"`으로 가져오면 패키지 이름은 `tongmun`이다. 전송에는 [coder/websocket](https://github.com/coder/websocket)을 쓴다. 운영자가 조직 연결을 선택했을 때만 `Connect`를 호출한다. 로컬 예제의 `token`은 이 인스턴스에 발급한 값이고, `ctx`에는 호출자가 작업에 맞는 기한을 지정한다.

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

수신자는 메시지를 다시 받아도 중복 처리하지 않도록 발행자와 메시지 ID를 함께 기록한다. 연결이 끊어졌을 때의 재시도 간격과 업무 상태 보존은 호출자가 맡는다.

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

- 상태 응답의 payload에는 요청 메시지의 `id`를 담은 `request_id`가 더 있다. 메시지의 `subject`는 `operation`이다.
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

### 메시지 형식

WebSocket 텍스트 메시지 하나에 UTF-8 JSON 객체 하나를 담는다. 메시지는 최대 1 MiB(1,048,576바이트)다. 모든 객체에는 문자열 `type`과 숫자 `version`이 있고, `version`은 `1`이다.

| 보내는 쪽 | `type` | 그 밖의 필드 | 성공 응답 |
|---|---|---|---|
| 토문 | `register` | `instance`, `publish`, `subscribe` | `registered` |
| 토문 | `unregister` | `instance` | `unregistered` |
| 토문 | `publish` | `id`, `publisher`, `topic`, `occurred_at`, `subject`, `payload` | `accepted` |
| 토문 | `ack` | `publisher`, `id` | `acked` |
| 서버 | `registered` | `instance` | |
| 서버 | `unregistered` | `instance` | |
| 서버 | `accepted` | `instance`, `publisher`, `id` | |
| 서버 | `delivery` | `publisher`, `id`, `topic`, `occurred_at`, `subject`, `payload` | 토문이 `ack`를 보낸다 |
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

### 거절

```json
{"type": "error", "version": 1, "code": "<거절 사유>"}
```

`error`에는 어떤 요청을 거절했는지 적는 필드가 없다. 아래 순서 규칙에 따라 응답을 기다리던 요청의 결과로 본다.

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
- 서버는 `ack`를 받지 못한 메시지를 재등록 후 다시 배달한다.
- 응답을 받지 못한 `publish`는 접수 여부를 알 수 없다. 재등록한 뒤 같은 `id`로 다시 보낸다.
- 연결이 끊겨도 토문의 자체 업무는 계속한다. 외부 판단이 필요한 과업만 보류한다.

연결이 살아 있는지와 업무가 정상인지는 따로 확인한다.

### 메시지 계약 v1에서 통일하지 않은 항목

| 항목 | 정할 것 |
|---|---|
| 거절 | `code` 값의 목록, 거절한 뒤 연결을 유지할지 |
| 인증 실패 | WebSocket을 열기 전에 거절할 때의 HTTP 상태 코드 |
| 재접속 | 토문이 스스로 다시 접속할지, 접속 간격과 응답 제한 시간 |
| 설정 | 각 토문의 연결 명령과 설정 방식. Go 공용 세션은 위 환경변수를 사용한다. |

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
| `yongol/cli/services/message/Serve.md` | 중개 서버 실행 업무 |
| `yongol/cli/services/policy/` | 접속·등록·발행·전달 정책 |
| `yongol/cli/custom/pkg/broker/` | WebSocket과 PostgreSQL 입출력, 서버 시험 |
| `go/pkg/tongmun/` | 독립 Go SDK와 합성 서버 시험. 모듈 루트는 `go/`다. `session.go`는 공용 세션, `lock_*.go`는 운영체제별 파일 잠금 |
| `yongol/cli/services/app/Check.md` | `tongmun check`의 업무 명세(Tangdown) |

## 라이선스

통문의 서버 명세와 구현, Go SDK는 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일을 배포할 때는 실제 빌드에 포함된 모듈의 고지도 함께 확인한다.
