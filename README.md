# 통문(Tongmun) · v0.0.1

[![통문 설치판 v0.0.1](https://img.shields.io/badge/tongctl-v0.0.1-222222)](https://github.com/tongmun/tongctl/releases/tag/v0.0.1)

통문(通文, Tongmun)은 외부 인증·인가와 서비스별 중계를 맡는 용골 기반 게이트웨이와 Go 클라이언트를 제공한다. 토문은 하나의 목표를 지속적으로 책임지고, 필요한 기능을 어떤 순서로 쓸지 결정하는 프로그램이다.

| 목적 | 시작점 |
|---|---|
| 중개 서버를 직접 운영한다 | [서버 빌드와 실행](#중개-서버-실행) · [승인과 철회](#승인과-철회) |
| Go 프로그램에서 결과를 보고하고 상태 요청에 답한다 | [공용 세션](#공용-세션) |
| 직접 발행·구독하고 수신 확인 시점을 제어한다 | [Go 클라이언트](#go-클라이언트) · [언어 독립 메시지 계약 v1](#메시지-계약-v1) |
| 한 번씩 발행하고 받아 간다 | [키 기반 WSS](#키-기반-wss) |

현재 실행 가능한 업무는 `tongmun serve`다. `tongmun check`는 명세만 있으며 실행하면 미구현 오류로 종료한다. 업무 배정·제출·검증은 보류 중이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 초기 설치와 공개 범위

[`tongctl init`](https://github.com/tongmun/tongctl#비공개-초기-설치)은 공용 PostgreSQL과 cert-manager, 최초 신뢰 및 관리자 등록, 통문·MsgMan·TRMan·FrontMan·GateMan·AuditMan을 비공개로 준비하는 설치 경로다. 현재 구현과 오프라인 배포 입력은 검증 중이다. MsgMan은 1개이며 GateMan과 AuditMan도 필수다. 공개망 노출이나 선택 토문의 수동 연결은 초기 설치에 포함하지 않는다.

아래 기존 `k8s/tongmun`의 NodePort 예시는 별도 개발용 배치다. 그대로 초기 설치 묶음으로 사용할 수 없다. 최초 관리자는 설치 전 검토하며 재실행으로 교체하지 않는다. 실제 로그인에는 기존 여섯 설정과 OAuth 리디렉션 등록, 인증서·데이터베이스 권한 및 허용된 이메일이 필요하다. 준비 상태와 로그인 화면 응답만으로 관리자 인증이나 실감사 확인을 대신할 수 없다.

### 최초 관리자 로그인 확인

설치기는 설치마다 무작위 소문자 16진수 64자리 `TONGMUN_INSTALL_ID`를 새 통문 파드에 지정한다. 이 값은 공개 가능한 구분자다. 로그인 URL·헤더와 권한에는 쓰지 않는다. 관리자는 평소처럼 도메인 루트에서 로그인한다.

통문은 기동 후 Google 인증이 완료될 때 받은 임시 토큰과 2단계 인증 성공 후 발급한 액세스 토큰의 해시를 차례로 메모리에서 대조한다. `TONGMUN_OIDC_ALLOWED_EMAILS`가 지정한 단일 관리자만 대상이며 `TONGMUN_REMOTE_ADMIN`이 있다면 같은 계정이어야 한다. 새로 교환한 웹 세션에서 액세스 토큰 만료 전까지 FrontMan의 `GET /` HTML과 `GET /api/front/home`의 해당 사용자 및 서비스 목록을 모두 확인하면 `tongmun.install.ready` 로그에 `installation` 필드만 추가한다. 파드 기동당 한 번 기록한다. 기존 쿠키만으로는 완료되지 않는다.

설치기는 이번 설치의 ID와 시작 시각, 해당 파드를 대조한다. 확인 중 파드가 바뀌거나 여러 창에서 인증을 시작했다면 같은 파드에서 마지막으로 시작한 로그인을 다시 완료한다. ID가 없거나 형식이 다르면 일반 인증은 그대로 동작하고 설치 완료 로그는 남기지 않는다. 개별 앱의 열람 여부는 별도로 확인한다.

## 문 둘

| 문 | 쓰는 참가자 | 인증 | 규격 |
|---|---|---|---|
| wss | 계속 붙어 있는 토문 | 상호 TLS | [메시지 계약 v1](#메시지-계약-v1) |
| wss 8444 | tongctl | 키(Bearer) | [키 기반 WSS](#키-기반-wss) |
| https 8444 | 로그인·파일·웹·API | 키 또는 브라우저 세션 | [https 문](#https-문) |

보고와 명령은 모두 승인된 주제로 발행한다. 대상 인스턴스를 지정하면 해당 구독자에게만 전달한다. 지정하지 않은 발행은 그 주제를 받을 권한이 있는 모든 구독자에게 간다. [답](#답)은 요청한 쪽에만 간다.

브라우저와 tongctl은 8444를 쓴다. 기기 mTLS의 수신 주소는 `TONGMUN_URL`이 정한다(이 문서의 예는 8443). 어느 문에서든 다음 셋은 서로 다른 사건이다.

| 사건 | 표시 | 뜻 | 뜻하지 않는 것 |
|---|---|---|---|
| 접수 | `accepted` | MsgMan이 메시지와 받을 이별 전달 기록을 저장했다 | 누가 받았다, 받을 이가 있다 |
| 수신 확인 | `ack` → `acked` | 구독자가 메시지를 처리했거나 나중에 처리할 수 있게 저장했다 | 업무가 끝났다, 요청을 받아들였다 |
| 업무 결과 | 구독자가 새로 발행한 메시지. `reply_to`로 요청을 가리킨다 | 그 payload에 적힌 대로다 | |

## MsgMan으로 이관

통문은 브라우저가 요청한 웹 화면과 REST API의 서비스별 권한을 확인하고 등록된 해당 서비스로 HTTPS 요청을 직접 중계한다. 메시지 송수신용 MsgMan 연결은 WSS다. MsgMan도 자체 사용자 화면을 제공할 경우 다른 MAN처럼 서비스 이름 `msgman`으로 등록해 웹 경로 `/msgman/`과 API 접두사 `/api/msgman/`를 사용한다. 이 경로 규칙만으로 사용자 화면이나 관리 API가 만들어지지는 않는다.

외부 책상토문은 통문의 기존 WSS 경로에 붙는다. 내부 쿠버토문은 내부망의 MsgMan에 mTLS로 직접 붙는다. 통문은 외부 인증서 체인과 승인 상태를 확인하고 각 연결을 독립된 MsgMan 연결로 중계한다. 외부가 보낸 위임 헤더와 쿠키는 쓰지 않는다. 통문은 확인한 외부 인증서 DER를 표준 base64로 인코딩한 `X-Tongmun-Client-Cert` 한 개만 붙인다. MsgMan은 내부 mTLS 인증이 끝난 뒤 통문 전용 인증서의 SHA-256 지문이 일치할 때만 이 헤더를 받는다.

| 통문 설정 | 값 |
|---|---|
| `TONGMUN_MSGMAN_URL` | 내부 전용 `wss://호스트:포트/ws` |
| `TONGMUN_MSGMAN_CA` | MsgMan의 서버 인증서를 검증할 CA PEM 경로 |
| `TONGMUN_MSGMAN_CERT` | MsgMan에서 위임을 승인한 통문 전용 클라이언트 인증서 PEM 경로 |
| `TONGMUN_MSGMAN_KEY` | 그 인증서의 개인 키 PEM 경로 |

네 항목을 모두 설정해야 메시지를 중계한다. 일부만 지정하면 기동에 실패한다. 모두 생략하면 웹과 인증 기능은 사용할 수 있지만 메시지 연결은 503으로 거절한다. MsgMan은 `MSGMAN_GATEWAY_SHA256`에 통문 전용 인증서 DER의 SHA-256 지문을 소문자 16진수 64자로 고정한다. 업무 토문과 인증서를 공유하지 않는다. 통문은 용골의 `OnRelay`로 외부 기기의 인증된 연결을 받고, `OnHTTP`로 HTTPS와 키 기반 WSS를 받는다. 양방향 메시지 바이트를 그대로 전달한다. 승인 철회·만료와 연결 중단은 두 연결에 반영한다.

통문은 사용자·승인·로그인·파일만 관리한다. MsgMan이 등록·발행·구독·수신 확인·보존·재전달과 메시지 원장을 맡는다. 이관 전에 기존 PostgreSQL을 백업하고 구판의 쓰기를 중단한다. 같은 데이터베이스에 통문 소유 표를 먼저 준비한 뒤 MsgMan으로 원장과 파일용 뷰를 초기화한다. 통문은 `file_publications`, `file_readers`에 SELECT만 필요하다. 새 개인 키 등록은 승인 행의 발행·구독 목록을 MsgMan이 해석한다. 기존 등록과 데이터는 그대로 둔다. 통문이 중단돼도 내부 WSS는 계속 사용할 수 있다. 첨부 파일 열람은 통문 복구를 기다린다.

양쪽의 `TONGMUN_OIDC_ALLOWED_EMAILS`와 `MSGMAN_UNACKED_FOR`를 일치시킨다. 미확인 원문 보관 기간은 0 초과 168시간 이하이며 기본 168h다. MsgMan 장애 시 다른 서버에 발행하거나 통문에서 대신 기록하지 않는다. 접수 결과를 알 수 없으면 같은 식별자와 내용으로 재시도한다.

### 키 기반 WSS

기존 로그인으로 받은 키를 사용해 **8444의 `/ws`** 에 HTTP/1.1 업그레이드를 요청한다. `Authorization: Bearer tmk1_…` 하나를 보내고 Origin, 쿠키, 질의 문자열은 넣지 않는다. 통문은 승인된 이름, 소유자 ID(소유자가 없으면 이름), 승인 행 버전(`xmin`)을 각각 패딩 없는 base64url로 인코딩해 `X-Tongmun-Instance`, `X-Tongmun-Principal`, `X-Tongmun-Revision`에 넣는다. 키와 해시는 전달하지 않는다. MsgMan은 전용 mTLS 지문과 위임된 세 값을 확인한다.

한 연결에는 요청 하나와 응답 하나가 있다. 등록 없이 `publish`, `pull`, `ack`를 보낸다. `pull`의 예는 다음과 같다.

```json
{"type":"pull","version":1,"limit":1,"wait":15,"reply_to_id":"q-1"}
```

`limit`은 1~100건, `wait`는 0~30초다. `reply_to_id`를 생략하면 다른 배달도 조회한다. 응답은 `{"type":"pulled","version":1,"deliveries":[]}` 형식이다. 받은 자료와 첨부 파일을 처리한 뒤 발행자와 ID를 지정해 별도 연결에서 확인한다. 지정 발행과 명령, 회신은 수신자가 없으면 `전달 불가`로 거절한다.

구형 `POST /v1/messages`, `GET /v1/deliveries`, `POST /v1/deliveries/ack` 경로는 유효한 요청에도 503을 반환한다. WSS를 지원하는 tongctl을 사용한다. 로그인, 키 조회, 파일 작업은 HTTPS를 유지한다.

## 독립 운용과 연결

**토문은 독립 운용이 기본이다.** 설치만으로 중개 서버를 찾거나 접속하지 않는다. 운영자가 연결을 명시적으로 설정한 토문만 서버에 접속한다.

MsgMan은 PostgreSQL에 구독자별 전달·수신 확인 기록을 30일 보존한다. **발행 원문은 전달하는 동안만 둔다.** 받을 이가 모두 확인하면 바로 비우고, 미확인 원문도 설정한 보관 기간이 지나면 비운다([원문과 기록의 보존](#원문과-기록의-보존)). 오래 둘 내용은 받는 토문이 저장한다. wss 문에서는 토문이 WebSocket으로 먼저 접속하고, 같은 연결로 메시지를 보내고 받는다. 토문은 수신 포트를 열지 않으며 서로의 실행 파일을 호출하거나 실행 경로를 등록하지 않는다.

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

서버의 수신 주소는 IP와 포트, `/ws` 경로를 지정한다. 예시의 루프백 주소는 같은 컴퓨터에서만 접근할 수 있다. 원격 접속을 받으려면 수신 IP를 바꾸고 클라이언트가 접속할 DNS 이름이나 IP가 서버 인증서의 SAN에 있는지 확인한다. 원격은 TLS 1.3 상호 인증을 사용한다. 서버는 전용 CA의 클라이언트 인증 체인과 승인한 URI SAN을 검사한다. 기기용 WSS에서는 Bearer를 보내면 거부한다. 클라이언트도 서버 인증서의 신뢰 체인과 접속 대상 이름을 검증해야 한다. 실패해도 평문으로 재시도하지 않는다.

`wss`로 띄우면 https 문도 8444에 함께 연다. 서버 인증서는 같은 것을 쓰고 클라이언트 인증서는 요구하지 않는다. **https 문은 `TONGMUN_URL`에 루프백 주소를 적어도 모든 주소에서 듣는다.** 막으려면 방화벽을 쓴다. `k8s/tongmun/`의 기본값은 클러스터 안에서만 닿게 한다.

**8444는 믿는 망에만 연다.** 메시지 작업은 본문을 읽기 전에 키를 확인한다. 키가 없거나 틀리면 본문을 읽지 않고 401로 답한다. 다만 로그인 작업은 키 없이 부르고, 횟수 제한은 주소마다 센다. 여러 주소에서 한꺼번에 청하면 기다리는 청의 자리가 차서 새 로그인이 막힐 수 있다. 이미 발급한 키와 wss는 그대로 돈다. Kubernetes에서는 [따로 켜야](#https-문을-밖으로-열기) 밖에서 닿는다.

### 개인 PC의 로컬 화면

`tongctl init`의 로컬 구성은 브라우저에서 `http://localhost:18080/`을 열면 FrontMan을 보여 준다. 호스트 포트는 설치할 때 바꿀 수 있다. **같은 PC의 다른 프로그램이나 사용자도 관리자 화면에 접근할 수 있다.** 혼자 관리하는 신뢰할 수 있는 PC에서만 사용한다.

설치 도구가 `tongmun-login`을 통해 아래 두 값을 함께 지정할 때만 파드의 `127.0.0.1:18080`에 HTTP 리스너를 연다. 호스트에서도 루프백으로만 포트를 전달한다. 이 포트는 Service, Ingress, 외부 터널에 연결하지 않는다.

| 설정 | 역할 |
|---|---|
| `TONGMUN_LOCAL_PORT` | 호스트 포트. 1024~65535. 브라우저의 Host와 Origin을 검증한다. |
| `TONGMUN_LOCAL_ADMIN` | 최초 관리자 주체. 단일 허용 이메일과 일치하고 FrontMan에 등록되어야 한다. |

로컬에서는 Google 자격 증명과 JWT·MFA 비밀을 넣지 않는다. 설치 도구는 비활성 리디렉션 주소와 관리자 식별자만 남긴다. 웹 화면은 앱별 등록과 RoleMan 인가를 거친다. 로그인·키 발급·기기 API는 이 HTTP 리스너에서 제공하지 않는다. 일반 HTTPS 및 기기용 WSS 리스너에는 로컬 관리자 권한이 적용되지 않는다.

### 외부 로그인

외부 전환 시 두 로컬 설정을 모두 제거한다. 로컬에서 처음 설치한 경우 `TONGMUN_REMOTE_ADMIN`에 인증할 Google 계정을 단독으로 지정하고 `TONGMUN_OIDC_ALLOWED_EMAILS`도 같은 값으로 맞춘다. FrontMan의 허용 목록에 `local@localhost.invalid`만 있는 경우에 한해 세션과 키의 실제 소유자를 검증한 뒤 내부 인가와 앱 전달에 기존 관리자 식별자를 유지한다. 처음부터 외부용으로 설치한 경우에는 이 매핑을 지정하지 않는다.

일반 HTTPS 로그인에는 다음 여섯 설정을 함께 사용한다. 초기 비공개 설치와 위 로컬 구성 외에는 일부만 지정하면 서버가 시작하지 않는다. 로그인이 닫히면 로그인은 503이고 **로그인으로 받은 키(개인 키)도 모두 401이다.** wss의 인증서 신원은 영향이 없다.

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
| `TONGMUN_OIDC_REDIRECT_URL` | `https://이름[:포트]/v1/login`. 구글에 등록한 리디렉션 주소와 같아야 한다. 사람이 여는 주소도 여기서 만든다. 예: `https://jw.tongmun.com/v1/login` |
| `TONGMUN_OIDC_ALLOWED_EMAILS` | 키를 허락할 수 있는 구글 계정. 쉼표로 나눈다. 빼면 그 사람의 키가 막힌다([소유자를 막기](#소유자를-막기)) |

서버는 로그인할 때 구글에 접속하므로 바깥으로 나가는 길과 시스템의 루트 인증서가 필요하다.

평문 루프백 주소는 과거 시험 구성이다. 이 판의 OnRelay는 mTLS가 없으면 401로 거절한다.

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

파드 안에서는 루프백이 아니므로 평문 `ws`를 쓸 수 없고 `wss` 상호 TLS만 쓴다. 클러스터 안의 토문은 내부 MsgMan으로, 밖의 토문은 `wss://<노드 주소>:30843/ws`로 접속한다. https 문은 안에서 `https://tongmun-https.tongmun.svc:8444`다. 생사 확인은 wss 포트가 열렸는지만 본다(TCP). 서버에 상태 확인용 접점이 없기 때문이다.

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

이 절은 MsgMan의 기본 보존 정책이다. 통문은 원장에 접근하지 않는다.

기간은 메시지를 접수한 때부터 DB의 시각으로 잰다. 정확히 그 기간이 된 때부터 지난 것이다.

| 무엇 | 언제까지 |
|---|---|
| 원문(`payload`, `subject`) | 받을 이가 모두 `ack`할 때까지. 마지막 `ack`를 적는 트랜잭션에서 비운다. 상한은 `MSGMAN_UNACKED_FOR`로 정한다. 기본 168시간이며 24시간으로 설정하면 하루만 둔다. 받을 이가 없으면 처음부터 저장하지 않는다 |
| 재발행을 견주는 지문 | 7일. 원문을 먼저 비워도 7일은 같은 `id`의 재발행을 전과 같은 기준으로 견준다 |
| 이력(발행자, `id`, 주제, `occurred_at`, `reply_to`, 이름별 배달·확인·실패 시각) | 30일. 달린 답이 아직 재발행될 수 있으면 그 답의 지문이 없어질 때까지 더 둔다(길어도 7일) |

- **설정한 보관 기간 안에 확인하지 않은 배달은 실패로 끝난다.** `deliveries.expired_at`에 시각을 적고 MsgMan은 만료 건수만 `WARN`으로 남긴다. 발행자에게 알리는 메시지는 없다. 그 뒤로는 다시 배달하지 않고, 늦은 `ack`는 `확인할 배달 없음`(404)으로 거절한다. 다시 보내도 결과는 같으므로 그 배달은 끝난 것으로 다룬다. 기간 안에 한 `ack`는 나중에 되풀이해도 `acked`다.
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

관리자가 별도 DB 권한으로 다음 형식의 매개변수 쿼리를 실행한다. 주제 배열은 정확히 일치하는 문자열만 허용한다. 초기 생성은 관리자 역할로 수행한 뒤 서버를 중지한다. 일반 실행은 별도 역할에 아래 권한만 준다. 승인 행 하나에 토큰과 인증서 신원을 동시에 등록할 수 없다.

```sql
INSERT INTO tongmun.approvals(instance,cert_uri,expires_at,publish,subscribe)
VALUES ($1,$2,$3,$4::text[],$5::text[]);
UPDATE tongmun.approvals SET revoked_at=clock_timestamp() WHERE instance=$1;
```

| 대상 | 통문 실행 역할의 권한 |
|---|---|
| 스키마 `tongmun` / 시퀀스 | USAGE |
| `approvals` | SELECT. 로그인으로 키를 발급하려면 INSERT, 갱신하려면 UPDATE(`token_hash`, `publish`, `subscribe`, `expires_at`, `file_limit`)를 더한다 |
| `files` | SELECT, INSERT, UPDATE, DELETE |
| `file_publications`, `file_readers` | SELECT |
| `registrations`, `messages`, `deliveries` | 없음 |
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

개인 키의 주제는 승인 행에서 바꾼다. MsgMan은 승인 버전이 바뀐 연결을 닫는다.

```sql
BEGIN;
UPDATE tongmun.approvals SET publish=$2::text[], subscribe=$3::text[] WHERE instance=$1;
COMMIT;
```

#### 로그인 청이 가득 찼을 때

남이 청을 쏟아 로그인이 막히면 관리자가 비운다. 기다리던 정상 청도 함께 사라지므로 다시 청해야 한다.

```sql
DELETE FROM tongmun.key_requests WHERE status = 'pending';
```

### 기존 배포판에서 이전

[MsgMan으로 이관](#msgman으로-이관)을 먼저 확인한다. 구형 배포판의 스키마가 `msgman`이면 운영자가 백업과 대상 스키마를 검토한 뒤 이전한다. 통문은 기존 스키마 이름 변경이나 메시지 이전을 자동으로 실행하지 않는다. 기존 Kubernetes 매니페스트에는 위임 인증서와 MsgMan 주소가 없을 수 있다. 운영 적용은 별도 절차다.

### 인증과 권한을 나누는 기준

- 서버는 접속할 때 토큰 또는 클라이언트 인증서로 신원을 확인한다. 등록 메시지에 적은 이름만으로 신원을 부여하지 않는다.
- 등록, 발행, 전달, 수신 확인을 허용할지는 MsgMan이 판정한다. 승인된 연결에도 허용한 주제만 전달한다.
- 토문은 받은 업무를 실행할지 자체 정책으로 결정한다. 서버의 수신 확인은 업무 승인을 뜻하지 않는다.

## Go 클라이언트

Go 1.23 이상에서 사용한다. 이 저장소를 애플리케이션과 같은 상위 폴더에 `tongmun`이라는 이름으로 받아 두었다면 애플리케이션의 Go 모듈 루트에서 다음과 같이 연결한다.

```sh
go mod edit -replace=github.com/tongmun/tongmun/go=../tongmun/go
go get github.com/tongmun/tongmun/go/pkg/tongmun
```

`import "github.com/tongmun/tongmun/go/pkg/tongmun"`으로 가져오면 패키지 이름은 `tongmun`이다. 전송에는 [coder/websocket](https://github.com/coder/websocket)을 쓴다. 운영자가 조직 연결을 선택했을 때만 `Connect`를 호출한다. 아래 예제의 `cert`와 `roots`는 뒤에 설명한 인증서와 서버 CA 풀이다. `ctx`에는 호출자가 작업에 맞는 기한을 지정한다.

```go
cfg := tongmun.Config{
    URL:       "wss://tongmun.example.org:8443/ws",
    RootCAs: roots,
    ClientCertificate: &cert,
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

아래처럼 `Connect` 전에 서버 CA와 토문 전용 인증서를 설정한다. WSS는 Bearer 토큰 없이 인증한다. `caPEM`은 신뢰하는 서버 CA의 PEM 바이트다. 인증서·키·토큰을 저장소에 넣지 않는다. CA는 이 연결에서만 신뢰하며 운영체제의 인증서 저장소는 바꾸지 않는다.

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

수신자는 메시지를 다시 받아도 중복 처리하지 않도록 발행자와 메시지 ID를 함께 기록한다. 연결이 끊어졌을 때의 재시도 간격과 업무 상태 보존은 호출자가 맡는다. `Message` 복합 리터럴에는 필드 이름을 적는다.

### 일반 업무 회신

발행자는 요청을 보내기 전에 회신 주제를 구독한다. 담당자는 `Receive`로 받은 요청의 발행자와 ID를 `ReplyTo`에 함께 담는다. `response`는 요청별로 한 번 만든 뒤 저장해 둔 `tongmun.Message`다. 재시도할 때도 ID, 발생 시각, 본문과 수신 대상을 바꾸지 않는다.

```go
req, err := c.Receive(ctx)
if err != nil {
    return err
}
response.Kind = "report"
response.ReplyTo = &tongmun.MessageRef{Publisher: req.Publisher, ID: req.ID}
if err := c.Publish(ctx, response); err != nil {
    return err
}
return c.Ack(ctx, req)
```

`Publish`는 회신 접수 결과까지 기다린다. 회신 거절이나 연결 중단 시 일반 발행으로 바꾸지 않는다. `Receive`는 회신의 `ReplyTo`를 보존하고 요청자가 자신인지 검증한다. 요청자는 `ReplyTo.Publisher`와 `ReplyTo.ID`로 원요청을 찾는다. 일반 메시지의 `ReplyTo`는 nil이다.

`Message.Kind`는 `"report"` 또는 `"command"`다. 생략하면 기존 보고로 해석한다. `Message.Recipient`에는 대상 인스턴스 이름을 담은 문자열의 포인터를 준다. nil은 수신자 생략이며 빈 문자열을 가리키면 발행을 거절한다. 회신에 수신자를 명시하면 요청자와 같아야 하고 명령은 회신으로 보낼 수 없다.

### 공용 세션

`Start`가 여는 세션은 최초 접속에 실패하거나 연결이 끊어지면 종료된다. 계속 실행되는 프로그램이 재시도 간격과 재등록을 관리한다. 인증서를 갱신했다면 다음 연결에서 새 인증서를 사용했는지 확인한다. MsgMan 원장에 등록 행이 남아 있어도 현재 접속을 증명하지는 않는다.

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
| 8443 기기 mTLS와 8444 키 WSS | 지정 명령, 회신, 조회, 확인 및 게이트웨이 중단 후 내부 직결을 합성 환경에서 검증했다. |
| ACK 전 연결 종료 | 재접속해 등록하자 같은 메시지가 다시 왔다. ACK를 보내자 다음 메시지가 왔다. |
| 잘못된 로컬 토큰, 신뢰하지 않는 서버 CA, 클라이언트 인증서 누락, 다른 인스턴스의 인증서 | 접속 또는 등록이 거절됐다. |
| 연결 중 인스턴스 승인 철회 | 기존 수신 대기가 오류로 끝나고 재접속도 거절됐다. |

분리 검증에서는 합성 PostgreSQL에 통문 역할을 따로 두고 메시지·등록·배달 표의 SELECT 권한 없이 시험했다. 8443 기기 인증, 8444 키 위임, 지정 발행과 회신 필터, 권한 철회, 10·40·1024 MiB 파일의 해시 일치, 통문 중단 후 MsgMan 내부 직결을 확인했다. 브라우저 세션과 사용한 토큰 식별자는 프로세스 메모리에 보관한다. 여러 통문 인스턴스에서 세션과 재사용 차단 상태를 공유하지 않는다.

### Go 구독 조건

`Config.SubscriptionRules`는 구독 주제별 `SubscriptionRule{Topic, Tangdown}` 목록이다. `nil`은 등록 프레임에서 생략한다. MsgMan에 저장한 조건이 있으면 재접속 때 같은 문서를 다시 전달해야 한다. 빈 배열은 해당 신원의 기존 조건을 명시적으로 해제한다. 구독 목록에 있는 주제당 한 문서씩 32개까지, UTF-8로 한 건 8,192바이트, 합계 65,536바이트가 상한이다. 통문은 프레임 원문을 중계한다. 실제 규칙 해석과 새 메시지의 수신자 판정은 MsgMan이 맡는다. 지정·회신 대상이나 허용 주제 범위를 넓히지 않는다.

## 메시지 계약 v1

### 접속

| 방식 | 주소 | 허용 범위 |
|---|---|---|
| 상호 TLS 1.3 이상 | `wss://host:port/ws` | 서버 인증서와 호스트 이름을 검증한다. 서버는 토문의 클라이언트 인증서와 승인 목록을 확인한다. |

- 어느 방식을 쓸지는 운영자가 설정한 주소로 정한다. **`wss` 접속이나 인증서 검증에 실패해도 `ws`로 바꾸거나 검증을 끄고 다시 시도하지 않는다.**
- 8444 키 인증은 [키 기반 WSS](#키-기반-wss)를 따른다. 아래는 mTLS 계약이다.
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

WebSocket 텍스트 메시지 하나에 UTF-8 JSON 객체 하나를 담는다. 메시지는 최대 1 MiB(1,048,576바이트)다. 발행은 구독자에게 갈 `delivery`로 바꾼 크기가 목록용 64바이트를 뺀 1,048,512바이트 이하여야 한다. `delivery`는 HTML 문자(`<`, `>`, `&`)를 이스케이프하지 않은 JSON으로 잰다. 모든 객체에는 문자열 `type`과 숫자 `version`이 있고, `version`은 `1`이다. 키의 순서는 정하지 않는다. 서버는 `payload`를 발행자가 적은 글자 그대로 배달한다(토큰 사이의 공백만 뺀다). `payload`의 수는 1,000자, 지수는 ±1,000까지다. 넘으면 `요청 형식 오류`다.

| 보내는 쪽 | `type` | 그 밖의 필드 | 성공 응답 |
|---|---|---|---|
| 토문 | `register` | `instance`, `publish`, `subscribe`, 선택 `subscription_rules` | `registered` |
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

선택 필드 `kind`는 `report` 또는 `command`다. 선택 필드 `recipient`는 수신 인스턴스 이름이다. 생략만 전역을 뜻한다. 명시한 빈 이름, 공백, null은 거절한다. 이름을 지정해도 기존 구독 및 승인 검사는 그대로다. 지정한 대상에게 전달할 수 없거나 명령·회신을 받을 이가 없으면 `전달 불가`로 거절한다. 일반 전역 보고는 수신자가 없어도 접수될 수 있다. 발행 ID를 재사용할 때는 최초에 생략한 필드도 그대로 생략한다. 특히 `kind`를 생략했다가 같은 ID로 `report`를 명시하면 내용 충돌이다. 명령을 처리한 쪽은 성공·실패·거절 결과를 `reply_to`가 있는 보고로 보낸다. 메시지 처리에는 WSS만 사용한다.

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

`error`에는 어떤 요청을 거절했는지 적는 필드가 없다. 아래 순서 규칙에 따라 응답을 기다리던 요청의 결과로 본다. 거절해도 연결은 유지한다. 아래 표의 HTTPS 코드와 상태는 구형 계약을 비교하기 위한 기록이다. 새 `code`가 늘 수 있으므로 모르는 값은 거절로만 다룬다.

| wss `code` | https `code` | 상태 | 뜻 |
|---|---|---|---|
| `요청 형식 오류` | `bad_request` | 400 | 형식이 맞지 않는다. wss에서는 모르는 버전과 종류, 바이너리, 배달로 바꾼 크기가 1 MiB를 넘는 발행도 여기 든다 |
| `인증 안 됨` | `unauthorized` | 401 | 승인이나 키가 없거나, 끊겼거나, 만료됐거나, 키의 소유자가 막혔다 |
| `전달 불가` | | | 지정 발행, 명령 또는 회신을 받을 수 있는 대상이 없다 |
| `본인 아님` | | | 자기 이름이 아닌 이름으로 등록·해제·발행했다 |
| `발행 주제 권한 없음` | | | 허락되지 않은 발행 주제를 등록했다. 등록 전체가 거절된다 |
| `구독 주제 권한 없음` | | | 허락되지 않은 구독 주제를 등록했다. 등록 전체가 거절된다 |
| `등록 전 요청` | `not_registered` | 403 | 등록하지 않았다 |
| `등록 안 된 발행 주제` | `topic_not_registered` | 403 | 등록하지 않은 주제로 발행했다. 키에 허락되지 않은 주제도 보통 이것이다 |
| `허용 안 된 발행 주제` | `topic_not_allowed` | 403 | 등록한 뒤 허락이 없어진 주제로 발행했다 |
| `답할 요청 없음` | `reply_not_allowed` | 403 | 배달받은 요청이 아니거나, 그 주제를 받을 승인을 잃었거나, 요청의 이력 기간이 끝나 답할 수 없다 |
| `발행 내용 충돌` | `message_conflict` | 409 | 같은 발행자와 `id`로 다른 내용을 이미 발행했다. 발행한 지 7일이 지나 내용을 견줄 수 없을 때도 이것이다 |
| `확인할 배달 없음` | `delivery_not_found` | 404 | 이 이름이 받은 적 없는 배달이거나, 미확인 원문 보관 기간이 지나 실패로 끝난 배달이다 |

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
- 서버는 `ack`를 받지 못한 메시지를 재등록 후 다시 배달한다. 미확인 원문 보관 기간이 지난 것은 [실패로 끝나](#원문과-기록의-보존) 다시 오지 않는다.
- 응답을 받지 못한 `publish`는 접수 여부를 알 수 없다. 재등록한 뒤 같은 `id`로 다시 보낸다.
- 연결이 끊겨도 토문의 자체 업무는 계속한다. 외부 판단이 필요한 과업만 보류한다.

연결이 살아 있는지와 업무가 정상인지는 따로 확인한다.

### 메시지 계약 v1에서 통일하지 않은 항목

| 항목 | 정할 것 |
|---|---|
| 인증 실패 | WebSocket을 열기 전에 거절할 때의 HTTP 상태 코드. 지금 서버는 승인되지 않았으면 401, `Origin`이 있으면 403이나 404, 경로가 `/ws`가 아니면 404, WebSocket 요청이 아니면 426, 받을 수 있는 연결을 넘으면 503이다 |
| 재접속 | 토문이 스스로 다시 접속할지, 접속 간격과 응답 제한 시간 |
| 설정 | 각 토문의 연결 명령과 설정 방식. Go 공용 세션은 위 환경변수를 사용한다. |

## 외부 요청과 RoleMan 인가

0.2.1 서버 생성에는 작업별 `authz.json`과 `internal/oplog.TraceID`를 제공하는 용골이 필요하다. 앞선 버전의 생성기로는 이 소스의 서버를 빌드할 수 없다.

통문은 외부 서비스 요청과 WSS 연결의 신원을 확인하고 기존 허용 범위를 검사한 뒤 RoleMan에 동기 인가를 요청한다. 서비스 중계와 MsgMan 위임은 해당 요청에 대한 명시적 허용이 있어야 시작한다. RoleMan의 자원 담당 서비스는 `tongmun`이다. 업무 데이터에 대한 권한과 메시지 주제 권한은 각 담당 서비스가 별도로 확인한다.

| 설정 | 입력 |
|---|---|
| `TONGMUN_ROLEMAN_URL` | `https://roleman.roleman.svc:8443/v1/authorize`. 격리 시험은 루프백 IP와 전용 포트를 사용한다. |
| `TONGMUN_ROLEMAN_CA` | RoleMan 서버 신뢰 CA PEM 파일 경로 |
| `TONGMUN_ROLEMAN_CERT` | 통문 전용 클라이언트 인증서 PEM 파일 경로. CN과 유일한 DNS SAN은 모두 `tongmun` |
| `TONGMUN_ROLEMAN_KEY` | 위 인증서의 개인 키 파일 경로 |
| `TONGMUN_ROLEMAN_ROUTES` | 신뢰된 용골 생성물 전용 읽기 전용 디렉터리의 절대 경로 |

해당 배포판의 용골이 출력한 `authz.json`을 서비스별로 `<service>.json` 이름으로 준비한다. 스키마는 `yongol-authz/v1`이다. `frontman.json`은 등록 이름 `front`에 대응한다. 통문 자체 키 API에는 `tongmun.json`이 필요하다. HTTP 메서드와 OpenAPI 경로가 일치해야 한다. 마지막 슬래시는 구분하며 정적 경로가 단일 구간 매개변수보다 우선한다. 관측 전용 경로는 작업을 부여하지 않는다. 등록 서비스와 인증서 설정은 기동 시 읽고 HTTP 작업 목록은 요청마다 확인한다.

| 경로 | 확인한 주체와 세션 | 자원과 행위 |
|---|---|---|
| 브라우저 서비스 HTTPS | MFA가 유지된 사용자 이메일과 서버가 쿠키와 별도로 만든 세션 식별자 | `route/<등록 이름>`과 용골 `operation_id` |
| APP·ADM의 `/ws/<등록 이름>` | 같은 브라우저 신원과 세션, 등록상 WS 허용 필수 | 같은 자원과 `connect` |
| 외부 기기 mTLS `/ws` | 승인된 `tomun/<instance>`와 현재 승인 버전 | `route/tongmun`과 `connect` |
| 운영자가 등록한 기기 키 `/ws` | 승인된 `tomun/<instance>`와 현재 승인 버전 | `route/tongmun`과 `connect` |
| 프론티어 위임 키 `/ws` | `frontier/<instance>`와 승인 버전, 실제 소유자 이메일을 위임자로 대조 | `route/tongmun`과 `connectFrontier` |
| `/v1/whoami`, 파일 API와 `/api/tongmun/` 대응 경로 | 동일한 기기 등록 또는 프론티어 위임 대조 | `route/tongmun`과 용골 `operation_id` |

승인 버전은 `approval/<instance>/<xmin>`으로 현재 PostgreSQL 승인 행의 수명 안에서만 사용한다. 장기 고유 식별자로 보관하지 않는다. 키를 갱신하면 새 승인 버전에 맞춰 위임을 확인해야 한다. 로그인·인증 등록·세션 교환·로그아웃은 인증을 수립하거나 종료하는 기존 절차를 따른다. 폐쇄된 HTTPS 메시지 API는 계속 503을 반환한다. 쿠버토문이 MsgMan에 직접 접속하는 내부 연결은 이 중계 경로를 거치지 않는다.

RoleMan에는 요청 식별자, 위 표의 신원과 작업, 통문에서 확인한 진입 조건, 빈 경로 목록만 전달한다. 원 요청의 본문, 쿼리, 쿠키, 토큰, 인증서 원문은 전달하지 않는다. 본문 내용이나 저장소 경로를 검사해야 하는 업무는 서비스가 별도로 인가한다. 미등록 작업과 거절은 403, 인가 서버 연결 실패·응답 불일치·2초 시간 초과는 503으로 차단한다. 브라우저와 기기 연결은 아래 절차로 권한을 갱신한다.

### 기기 키와 위임 키

`GET /v1/whoami`는 해당 키의 승인 분류를 `actor_kind`에 담는다. 기기에는 `tomun`, 프론티어에는 `frontier`를 반환한다. 이름·신청 주제·요청 헤더는 기기 분류의 근거로 쓰지 않는다.

- 기기 등록은 운영자가 실제 기기와 소유자를 확인한 뒤 진행한다. [등록표](yongol/dbs/main/device_approvals.sql)에 현재 유효한 `tongmun.approvals`의 인스턴스, 소유자 ID, 키 해시, 현재 승인 행의 `xmin::text`를 데이터베이스 안에서 복사하고 유한한 만료 시각을 지정한다. 키와 해시를 화면이나 로그로 꺼내지 않는다. 운영 시 통문 실행 계정은 이 표에 조회 권한만 가져야 한다. 기존 DB는 소유자가 스키마와 권한을 먼저 준비한다.
- 기기 등록의 회수는 `revoked_at`에 기록하고 행을 보존한다. 만료·회수·소유자 불일치·키 재발급·승인 버전 변경 시 401로 거절한다. 등록이 변경되면 기존 소켓도 종료한다. 기존 기기 이름을 프론티어로 재사용하지 않는다. 승인된 운영자만 등록을 갱신할 수 있다.
- 기기 등록 이력이 없는 키는 별도 프론티어 신원과 현재 승인 행에 대한 위임이 RoleMan에서 확인되어야 한다. PhoneMan은 기기 등록과 직접 권한 부여가 끝난 뒤에만 전송한다. 앱에서 자체적으로 기기 권한을 부여할 수 없다.

### 장기 연결의 회수와 요청 추적

통문은 WSS 연결마다 신원 및 승인 상태를 500ms 주기로 재확인한다. 활성 연결은 통문 프로세스별로 내부 mTLS `GET /v1/version`의 정책 판만 최대 500ms 공유한다. 정책 변경을 확인하면 해당 연결에 대해 즉시 재인가한다. 같은 판에서는 55초 후 갱신하며 허용 기한은 RoleMan이 보낸 `valid_until`과 최대 60초 중 이른 시각이다. 만료 전 갱신이 되지 않거나 판 확인·인가가 실패하면 연결을 닫는다. 조회 주기와 네트워크 지연이 있어 정책 저장과 동시 종료는 보장하지 않는다.

외부에서 보낸 `X-Tongmun-Trace-Id`는 신뢰하지 않는다. 용골이 통문 경계에서 생성한 32자리 소문자 16진 추적 ID를 RoleMan의 `request_id`와 중계 대상 서비스의 `X-Tongmun-Trace-Id`에 공통으로 사용한다. WSS 재인가에는 최초 연결 ID를 사용한다. 추적 ID에는 신원·세션·업무 내용을 넣지 않으며 인증에 쓰지 않는다.

## 서비스가 소유하는 읽기 명령

서비스가 `GET /api/{service}/commands`에서 `CommandSet`을 제공한다. 통문은 해당 서비스의 용골 `authz.json`에 기록된 정확한 GET 경로와 작업 ID를 대조한다. 실제 작업은 `/api/{service}/commands/` 아래의 단일 고정 경로만 허용한다. 통문과 tongctl에 서비스별 명령을 추가하지 않는다. GateMan 앞단에는 외부에서 사용할 고정 경로를 별도로 등록한다.

1. tongctl은 기존 프로필의 Bearer 키로 목록을 요청한다. 통문은 키, 소유자, 기기 등록 또는 위임, 서비스별 이메일 허용 범위와 RoleMan의 `route/{service}` 자원에 대한 `CommandSet` 권한을 확인한다.
2. 통문은 목록에 있는 작업별로 RoleMan 인가를 요청한다. 거부된 작업은 목록에서 제외한다. 서비스 연결 실패, 잘못된 응답, 인가 서버 장애 시 해당 요청은 실패한다.
3. 실행 요청은 명령 목록과 해당 작업의 권한을 다시 확인한다. 서비스에는 통문이 확인한 `X-Tongmun-Email`과 추적 ID, 명세에 맞는 단일 값 인자만 전달한다. 서비스는 자체 관리자 자격과 대상별 업무 권한을 별도로 확인한다. 쿠키, Origin, 본문을 동반한 명령 요청은 허용하지 않는다.

현재 TRMan과 AuditMan은 `ReadStatus`를 제공한다. 예를 들어 `tongctl commands --service trman`으로 허용된 작업을 보고 `tongctl commands --service trman --operation ReadStatus --args '{"service":"frontman"}'`으로 상태를 조회한다. TRMan의 미등록과 AuditMan의 관측 공백은 각 서비스가 반환한 그대로 해석한다.

명령 목록은 최대 32개, 작업별 필수 인자는 최대 8개다. 응답은 64 KiB 이하의 JSON 객체로 제한하고 선언된 1~32개 출력 필드의 수와 자료형을 검사한다. 지원 형식은 `string`, `integer`, `boolean`, `datetime`, `datetime?`이다. 조회 대상 인자 검증은 통문과 서비스가 맡으며 요청 인자를 RoleMan의 저장소 변경 경로로 해석하지 않는다.

## 브라우저와 서비스 권한

통문은 용골이 만든 기존 HTTPS 서버(기본 8444)의 `OnHTTP` 훅으로 브라우저도 받는다. `TONGMUN_SERVICES`가 없으면 브라우저 경로는 열리지 않는다. 아래는 합성 값이다. 실제로는 같은 신뢰 경계의 내부 서비스와 허락할 이메일만 등록한다.

```json
[
  {"name":"front","title":"첫 화면","group":"MAN","origin":"http://front.apps.svc:8080","emails":["one@example.org","two@example.org"]},
  {"name":"pushman","title":"PushMan","group":"MAN","origin":"http://pushman-web.pushman.svc:8080","emails":["one@example.org"]},
  {"name":"office","title":"결재","group":"MAN","origin":"http://office.apps.svc:8080","emails":["one@example.org"],"subscribe":["ask"]},
  {"name":"erp","title":"ERP","group":"APP","origin":"http://erp.apps.svc:8080","emails":["one@example.org"],"ws":true},
  {"name":"release","title":"릴리즈 관리","group":"ADM","origin":"http://release.apps.svc:8080","emails":["two@example.org"]}
]
```

- `front`는 필수다. 이름은 소문자로 시작하고 영문 소문자·숫자·하이픈을 63자까지 쓴다. 마지막 하이픈과 `api`, `ws`, `health`, `v1`, `tongmun`은 허용하지 않는다. `origin`은 경로 없는 HTTP(S) 주소다. 루프백과 사설 IP, `서비스.네임스페이스.svc`와 뒤에 `.cluster.local`을 붙인 주소만 등록한다.
- 통문은 기존 `TONGMUN_OIDC_REDIRECT_URL`의 HTTPS 호스트를 대조한다. 구글 로그인과 2단계 인증을 마친 사용자가 `TONGMUN_OIDC_ALLOWED_EMAILS`에도 있고 해당 서비스의 `emails`에도 있어야 한다. 이메일은 소문자로 적는다. MAN은 토문, APP은 일반 앱, ADM은 관리 화면이다. 한 그룹이나 서비스의 권한은 다른 서비스로 이어지지 않는다.
- [로그인 화면 업무](yongol/cli/services/login/LoginPage.md)는 `GET /v1/login`에서 쿼리 없는 진입, 기기 확인, OAuth 승인, OAuth 취소를 구분한다. [OpenAPI](yongol/cli/api/openapi.yaml)의 선택 쿼리 11개는 조합별로 허용한다. 잘못된 조합은 400이다. 화면을 반환하는 것과 로그인 완료는 별개다. 승인 코드 검증과 세션 처리는 후속 요청에서 수행한다.
- 로그인 입구는 `GET /api/tongmun/login`이다. Google과 MFA 확인 후 받은 15분 액세스 토큰은 `POST /api/tongmun/session`에서 한 번만 교환한다. `__Host-tongmun`은 Secure·HttpOnly·SameSite=Lax이며 교환 시점부터 최대 30일(720시간) 유효하다. 조회로 만료가 연장되지 않는다. 변경 요청과 WS는 같은 출처의 Origin이 필요하다.
- 로그인과 콜백의 파비콘은 기존 투명 소나무 PNG를 그대로 쓴다. PhoneMan은 검증한 확인 주소에 `#phoneman` 표시를 붙인다. 모바일 화면에서만 코드 입력을 생략한다. 로그인과 MFA를 거쳐 서버의 대기 요청에서 이름·코드를 대조한 뒤 사용자가 직접 승인하거나 거절한다. 명령줄 연결은 기존 수동 확인 화면을 쓴다.
- `/`, `/front`, `/front/`는 FrontMan으로, `/{서비스}/…`와 `/api/{서비스}/…`는 해당 서비스로 보낸다. `/api/tongmun/…`의 나머지 경로는 `/v1/…`과 같은 인증·권한 검사를 받는다. 브라우저 세션으로 기존 API 키나 클라이언트 인증서를 대신할 수 없다. 메시지 작업에는 WSS가 필요하다.
- 프록시는 Host를 유지한다. 외부 쿠키·Authorization·전달자·통문 신원 헤더를 제거하고 `X-Tongmun-Email`을 넣는다. FrontMan에만 허용한 서비스의 `name`, `title`, `group`과 해당 MAN에 지정한 `subscribe`를 담은 배열을 UTF-8 JSON으로 만들어 패딩 없는 base64url `X-Tongmun-Services`로 준다. FrontMan 자신은 목록에서 뺀다.
- **내부 서비스는 통문에서 온 요청만 받아야 한다.** 직접 접근이 가능하면 신원 헤더를 위조할 수 있다. 네트워크 경계를 별도로 적용해야 한다. 같은 출처의 스크립트는 로그인한 사람이 허용받은 다른 앱에도 요청할 수 있다. 신뢰할 수 없는 스크립트나 사용자 작성 HTML을 이 출처에 올리지 않는다.

### PushMan 등록 예시

위 예시에서 `one@example.org`만 FrontMan의 MAN 탭에서 PushMan을 연다. `GET /pushman/`은 화면, `GET /api/pushman/repos`는 저장소 목록, `PUT /api/pushman/policy`는 저장소 정책 변경 요청이다. 통문은 변경 시 동일한 HTTPS 출처를 확인하고 사용자 신원을 전달한다. 실제 변경 권한과 반출 방침은 PushMan에서 별도로 확인한다. 서비스 목록 등록만으로 GitHub를 연결하거나 반출을 승인하지 않는다.

웹 기능이 준비된 PushMan에만 위 항목을 추가한다. 예시의 `pushman-web`은 통문에서만 닿는 내부 HTTP 서비스다. Git SSH 포트와 구분하고 GateMan에서 허용할 경로·메서드·쿼리를 PushMan 명세와 맞춘다. MAN 전용 웹소켓은 열지 않는다.

### TRMan의 웹 등록 관측

정적 부트스트랩은 기존 등록을 그대로 쓴다. TRMan으로 관리할 MAN은 `TONGMUN_SERVICES`의 해당 항목에 `web` 객체를 추가한다. `version`은 허용한 판이고 `digest`, `openapi_sha256`, `policy_sha256`, `authz_sha256`은 각각 승인 이미지·OpenAPI·정책·용골이 생성한 경로 파일 원본의 `sha256:` 지문이다. 내부 주소는 `http://<name>.<name>.svc:<port>`여야 한다. 원하는 등록 정보만으로 운영자가 정한 경로와 이메일 목록을 바꿀 수 없다.

관측자 전용 Secret의 `ca.crt`와 `pgpass`를 `/run/trman`에 읽기 전용으로 마운트한다. `postgres.postgres.svc:5432`의 `tongmun` 데이터베이스에 `trman_web_tongmun` 역할로 서버 인증서를 검증해 연결한다. 이 역할은 `trman.web_desired` 조회와 `trman.web_receipts`에서 자신의 관측만 조회·기록한다. 마운트가 없으면 동적 항목은 접근과 목록에서 제외한다.

20초마다 최신 세대·기한·지문·서비스·경로·포트와 GateMan·RoleMan 관측을 대조하고 앱의 GET 진입 경로와 승인한 내부 TCP 연결을 확인한다. 이는 앱 업무 성공이나 사용자 인가를 의미하지 않는다. 관측을 DB에 반영한 인스턴스만 해당 세대를 열며 매 요청에 재확인한다. 조회 실패·만료·세대 변경 시 차단한다. FrontMan 위임 목록의 동적 항목에는 대조용 `webToken`을 넣는다. 사용자별 서비스 권한과 RoleMan의 작업별 인가는 별도로 적용한다.

### 브라우저 세션 저장과 전환

모든 HTTPS 인스턴스는 같은 PostgreSQL [웹 세션 표](yongol/dbs/main/web_sessions.sql)를 사용한다. 쿠키와 일회성 토큰 식별자(jti)는 SHA-256 해시만 보관한다. 원문 토큰은 저장하지 않는다. 같은 jti의 동시 교환은 하나만 성공한다. 로그아웃이나 새 쿠키로 교체된 세션도 만료까지 소비 기록을 유지하고, 만료된 행은 다음 정상 교환 때 정리한다.

각 요청은 DB의 만료·해지·계정 활성 시각·이메일·MFA 확인 시각과 현재 허용 목록을 확인하고 RoleMan에 서비스 권한을 묻는다. `POST /api/tongmun/logout`은 공유 DB 해지 성공 후 쿠키를 지우고 303으로 로그인 화면에 보낸다. DB 장애 시 503을 반환한다. 같은 파드의 연결은 즉시 취소하며 다른 파드의 WS는 기존 500ms 주기로 세션과 권한 변경을 확인한다. 이미 전달된 요청은 소급 취소할 수 없다.

기존 DB는 배포 전에 소유자 권한으로 [사용자 표](yongol/dbs/main/users.sql)에 `web_enabled_since TIMESTAMPTZ DEFAULT now()` 열을 추가하고 웹 세션 표를 만든다. 실행 역할에는 새 열 조회와 새 표의 SELECT·INSERT·UPDATE(revoked_at)·DELETE가 필요하다. 비활성화할 때는 활성 시각을 NULL로 지정하고 재활성화할 때는 그 시점의 현재 시각을 지정한다. 이전 세션은 복구되지 않는다. 최초 전환 시 기존 메모리 세션은 재로그인이 필요하다. 이후 같은 DB를 사용하는 파드 교체에서는 유지된다. 이 설정은 웹 전용이며 CLI·기기 승인이나 RoleMan 권한을 부여하지 않는다.

### 사용자 결정 요청

개별 `/ws/{서비스}`는 `ws`를 켠 APP·ADM만 허용한다. FrontMan은 내부 MsgMan에 직접 연결한다. 통문은 별도 구독·수신 확인을 하지 않는다. 이전 `/ws/tongmun`은 브라우저 인증과 접근 권한을 확인한 뒤 503으로 응답한다. 화면에는 허용된 MAN과 주제에 해당하며 해당 사용자가 결정할 요청만 전달한다.

## https 문

로그인·키 조회·파일 전송에 사용한다.

### 주소와 본문

- 외부 기준 주소는 `https://jw.tongmun.com`이며 메시지 연결은 `wss://jw.tongmun.com/ws`를 쓴다. 자체 설치 주소는 `https://이름[:포트]` 형식이다. 평문 http는 없다. 규격의 경로는 모두 `/v1/`로 시작한다.
- 파일의 바이트를 제외한 본문은 UTF-8 JSON 객체 하나다. 요청 본문은 1 MiB(1,048,576바이트)까지고, 넘으면 413이다. 파일은 [파일 전송](#파일-전송) 절차로 따로 올리고 메시지에는 참조를 넣는다.
- 응답을 다른 주소로 옮기지 않는다(3xx 없음). 클라이언트는 옮겨 가라는 응답을 따라가지 않는다.

| 요청 | 키 | 하는 일 | 성공(200)의 본문 |
|---|---|---|---|
| `POST /v1/login/requests` | 없이 | 키 발급을 청한다 | `request_id`, `user_code`, `verification_url`, `expires_at`, `interval` |
| `POST /v1/login/poll` | 없이 | 청이 허락됐는지 묻는다 | `status`, `name` |
| `GET /v1/whoami` | 필요 | 키의 이름과 허락된 주제를 묻는다 | `name`, `publish`, `subscribe`, 시한이 있으면 `expires_at` |

이름과 식별자(`name`, `publisher`, `id`, `topic`, `subject`)는 앞뒤 공백, 줄바꿈, NUL이 없는 1~256바이트 문자열이다.

### 파일 전송

일반 메시지의 상한은 그대로 1 MiB다. 파일은 인증된 https 문에서만 받는다. 서버가 읽고 쓸 수 있는 **전용 영구 폴더의 절대 경로**를 `TONGMUN_FILES_DIR`로 지정한다. 지정하지 않으면 파일 기능은 닫힌다. 서버 한 프로세스만 폴더를 사용한다. 서버가 새 폴더와 파일을 만들 때 권한은 각각 0700과 0600이다. 이 저장소의 Kubernetes 기본 배포에는 파일 보관용 볼륨과 경로가 없다.

승인 목록 `tongmun.approvals.file_limit`은 키 하나의 파일당 최대 바이트 수다. 기본은 41,943,040(40 MiB), 0이면 업로드를 막는다. 관리자가 신뢰를 확인한 책상토문이나 관리자 키에만 최대 1,073,741,824(1 GiB)를 지정한다. 이름이나 요청 본문으로 상한을 올릴 수 없다. 로그인으로 키를 교체하면 40 MiB를 넘던 상한은 다시 40 MiB가 된다. 기존 DB는 스키마 변경 권한이 있는 역할로 먼저 기동한다.

1. 발행 가능한 키로 `POST /v1/files`에 `message_id`, `size`(바이트), `sha256`(소문자 16진수)을 보낸다. 메시지 하나에는 파일 하나를 묶는다. 응답의 `file`은 `tmf1_`으로 시작하는 난수 참조다. 같은 내용으로 다시 요청하면 이미 받은 위치 `offset`과 같은 참조를 돌려준다.
2. 상태가 `uploading`이면 `PUT /v1/files/content?file=…&offset=…`에 1바이트부터 1 MiB까지 차례로 보낸다. `Content-Type: application/octet-stream`과 `Content-Length`가 필요하다. 서버가 본문을 읽기 전에 키와 현재 권한, 파일 소유자, 위치, 길이, 여유 공간과 동시 요청 수를 확인한다. 중단된 조각은 되돌린다. 앞서 받은 조각은 남으므로 첫 단계부터 다시 요청해 이어 갈 수 있다.
3. `POST /v1/files/complete`에 `file`을 보낸다. 서버가 전체 크기와 SHA-256을 확인한 뒤 `ready`로 답한다. 해시가 다르면 임시 내용을 비운다. 이미 `ready`이거나 `sent`이면 다시 올릴 필요가 없다.
4. 같은 키와 메시지 식별자로 발행한다. 기존 `tongctl`은 `payload.file`에 참조를 넣는다. `payload.file_id`로도 보낼 수 있다. `tmf1_` 참조 한 개만 쓴다. 다른 발행자나 다른 메시지에 묶인 참조는 거절한다. 이 검사는 wss와 https에 공통으로 적용한다.
5. 실제로 배달을 받은 뒤 수신을 확인하기 전에 `POST /v1/files/download`에 `publisher`, `id`, `file`을 보내 크기와 SHA-256을 확인한다. 같은 본문으로 `POST /v1/files/content`를 부르거나 `GET /v1/files/{id}`에서 id 자리에 파일 참조를 넣어 내용을 받는다. 현재 구독과 주제 승인이 모두 필요하다. 파일을 검증한 뒤 수신을 확인한다.

이름 하나당 보관 중인 파일은 100개, 합계 1 GiB까지다. 프로세스당 조각 네 개를 동시에 받고 디스크 여유 64 MiB를 남긴다. 저장 버퍼는 조각당 64 KiB다. 올리기 청부터 발행까지 한 시간, 접수 뒤에는 모두 확인할 때까지 최대 7일간 보관한다. 최근 쓰기 요청이 있으면 최대 3분간 정리를 보류하고 1분마다 정리한다. 파일 내용과 사용자가 고른 경로는 DB에 넣지 않는다. 발행 전에 만료된 파일의 기록은 청한 때부터 7일간 남는다. 그동안 같은 메시지 식별자로 파일을 다시 올릴 수 없으므로 새 식별자를 쓴다.

인증 실패는 401, 발행 권한 없음은 403, 접근할 수 없는 파일은 404, 아직 준비되지 않았거나 위치가 다르면 409, 크기 초과는 413, 보관량 초과는 429(`file_quota_exceeded`), 동시 요청 수 초과는 429(`rate_limit_exceeded`), 저장소 오류와 공간 부족은 503이다. 올리기 청과 끝맺기, 내려받기 청의 JSON은 64 KiB까지다.

생성된 서버의 `go test ./pkg/broker`는 임시 PostgreSQL과 합성 키를 쓴다. 중단, 재시작, 위조 참조와 수신 권한 철회를 확인한다. 저장 함수 시험은 10 MiB·40 MiB·1 GiB를 합성해 경계값과 할당량을 확인한다. 별도의 로컬 연동 시험에서 생성된 서버와 tongctl로 세 크기를 발행하고 다시 받아 SHA-256을 대조했다. 큰 파일 시험에는 디스크 여유가 2 GiB 넘게 필요하다.

### 키

- 꼴: `tmk1_` + 난수 32바이트의 base64url(채움 문자 없이 43자). 새 키는 모두 48자다. 호환을 위해 32바이트를 소문자 16진수 64자로 적은 키도 검사한다. 접두어 `tmk1_`는 비밀 감지기가 알아보라고 고정했다.
- 키는 쓰는 쪽마다 하나씩 따로 받는다. 키마다 이름, 발행할 수 있는 주제, 받을 수 있는 주제가 있다.
- 키의 이름이 발행자다. 통문 기록에서 키마다 갈려 보인다.
- 통문은 키 문자열 전체(`tmk1_` 포함)의 SHA-256(소문자 16진수)만 갖는다. 키 원문은 발급 때도 통문에 가지 않는다.
- 끊은 키, 만료된 키, [소유자가 막힌](#소유자를-막기) 키는 401이다. 만료 시각이 되는 순간부터 막히고, 기다리던 배달 조회도 곧 401로 끝난다. 지금은 로그인으로 받은 키에 시한을 두지 않는다.
- 이 키는 8444의 WSS에도 쓴다.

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
- 구형 HTTPS 메시지 요청은 503으로 종료하며 메시지 원장에 기록하지 않는다.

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
| `yongol/cli/custom/pkg/broker/` | 외부 승인·서비스 중계·파일·WSS 연결과 시험. legacy_*_test.go는 이관 전 자료를 재현하는 시험 전용 코드 |
| `go/pkg/tongmun/` | 독립 Go SDK와 합성 서버 시험. 모듈 루트는 `go/`다. `session.go`는 공용 세션, `lock_*.go`는 운영체제별 파일 잠금 |
| `yongol/cli/services/app/Check.md` | `tongmun check`의 업무 명세(Tangdown) |

## 라이선스

통문의 서버 명세와 구현, Go SDK는 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일을 배포할 때는 실제 빌드에 포함된 모듈의 고지도 함께 확인한다.
