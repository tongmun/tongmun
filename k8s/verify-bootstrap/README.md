# 비공개 설치 검증 Job

`tongctl init`이 신뢰 설정과 필수 서비스 준비 후 실행한다. 설치 묶음의 `service-account.json`과 `job.json`은 각각 단일 자원이다. CLI가 실행마다 Job 이름에 접미사를 붙인다. 전용 서비스 계정에는 Kubernetes API 토큰을 마운트하지 않는다. Job은 90초 내에 성공해야 하며 실패한 Job을 자동으로 재시작하지 않는다.

GateMan의 첫 요청에서 일시적인 DNS·TCP 연결 오류가 발생하면 1초 간격으로 처음을 포함해 최대 10회 연결을 시도한다. 연결당 최대 2초, 전체 게이트웨이 확인은 15초 이내다. TLS 검증 실패나 HTTP 응답 불일치는 즉시 중단한다. 응답 본문과 원본 오류는 출력하지 않는다. 감사 요청은 다시 발행하지 않는다.

## 첫 설치 전용 사전 점검

`init-v2` 묶음은 용골 생성물의 `backend`에서 기존 `check`를 빌드할 때 `-ldflags="-X verify-bootstrap/pkg/verify.mode=preflight"`로 점검 단계를 고정한다. 실행 인자나 환경변수로는 변경할 수 없다. 아래 조건을 모두 확인한 경우에만 종료 코드 0을 반환한다.

1. GateMan을 통한 로그인 경로에서 HTTP 503과 JSON `{"code":"service_unavailable","error":"로그인이 설정되지 않았습니다"}`를 확인한다. Google 로그인 설정 전의 계약만 허용하며 범용 장애 응답은 실패다.
2. 사용자 세션이 없는 FrontMan 홈과 TRMan 카탈로그 요청은 각각 401이어야 한다. 이는 통문 입구의 차단 확인이며 실제 서비스 화면에 접근했다는 증거는 아니다.
3. MsgMan에서 새 무작위 번호로 `action: preflight`인 지정 요청을 보낸다. 같은 요청을 참조한 감사맨의 `{"synthetic":false,"status":"preflight","message":"요청 번호"}` 응답을 확인하고 인수한다. 감사맨은 이 단계에서 등록과 상태·비상 저장소 쓰기를 점검한다.

사전 점검에 성공하면 표준 오류에 `preflight 통과, 실감사 미확인`을 남기고 표준 출력은 `{"verified":false}`로 유지한다. 관리자 로그인이나 승인된 서비스 접근, 센서·원장의 실제 가동은 여전히 미확인이다. 최초 점검과 실측판의 응답은 서로 호환되지 않는다.

## 기본 실측판의 성공 조건

1. GateMan의 내부 HTTPS 주소 `gateman-tongmun.gateman.svc:8444`로 TLS 1.3 상호 인증을 수행한다. HTTP Host는 사전 점검과 동일한 `bootstrap.tongmun.invalid`이다. 이 이름으로 DNS 조회나 외부 연결을 하지 않는다. 로그인 HTML은 2 MiB 이하이고 200과 `web-login` 표식을, 사용자 세션이 없는 FrontMan 홈과 TRMan 카탈로그는 각각 401을 반환해야 한다. 리디렉션은 따라가지 않는다.
2. 별도 인증서로 MsgMan의 `wss://msgman.msgman.svc:8443/ws`에 등록한다. 검증 계정 `verify-bootstrap`은 `audit.observed` 발행과 `audit.incident` 구독에 대한 유효한 사전 승인이 필요하다. Job은 등록을 승인하거나 연장하지 않는다.
3. 매번 새 128비트 요청 번호로 AuditMan에 지정 명령을 발행한다. 20초 안에 같은 번호에 대한 AuditMan의 실측 준비 보고를 받고 인수 확인까지 마쳐야 한다. 이전 요청에 대한 유효한 전용 회신은 인수하고 계속 기다린다. 다른 발행자, 일반 보고, 합성 자료, 누락·중복 필드, 인수 오류는 실패다.

4. 같은 회신에는 `roleman_manage_page_200`과 `roleman_read_state_200`이 모두 참이어야 한다. 최초 관리자 인증과 인가를 거친 `GET /roleman/` 관리 화면과 `GET /api/roleman/state` 상태 조회의 성공을 AuditMan이 실측한 증거다. 누락되거나 거짓인 값, 이전 세 필드 형식은 거절한다. 검증 Job은 관리자 세션이나 상태 원문을 전달받지 않는다.

401만으로는 서비스 접근이 입증되지 않는다. 정상 관리자 인증과 FrontMan 홈 200, 결정 채널 연결, TRMan 카탈로그 200, GateMan 방어 활성은 AuditMan의 실측 증거 계약에 의존한다. 검증 Job은 사용자를 대신해 로그인하거나 세션을 재사용하지 않는다. 실측 원장과 최신 증거가 공급되지 않으면 검증은 미완료다. 실측 보고가 없을 때 개별 원인을 추정하지 않는다.

## 필요한 사전 자원

모두 `tongmun` 네임스페이스에 준비한다. 실제 값은 묶음에 넣지 않는다.

| 종류 | 이름 | 키 |
|---|---|---|
| Secret | `verify-bootstrap-gate` | `tls.crt`, `tls.key`, `ca.crt` |
| Secret | `verify-bootstrap-msgman` | `tls.crt`, `tls.key` |
| ConfigMap | `verify-bootstrap-msgman-ca` | `ca.crt` |

두 신원과 서버 신뢰 기준은 분리한다. GateMan의 검증 전용 클라이언트 지문과 MsgMan의 승인 신원은 각 서비스 사전 설정에 일치해야 한다. 필수 볼륨이 없으면 파드가 시작되지 않을 수 있다.

## 빌드와 검증 범위

용골 인가 명세 생성 지원판으로 이 디렉터리의 `yongol`을 새 출력 디렉터리에 생성한다. 생성된 `backend`에서 `go test -race ./...`와 `go vet ./...`를 실행한다. 합성 HTTP 응답과 메시지 시험은 운영 검증을 대신할 수 없다. 실행 이미지에는 합성 모드가 없다.

Dockerfile의 입력은 Linux amd64 정적 바이너리 `artifacts/backend/verify-bootstrap`이다. 이미지의 고정 진입점은 `/verify-bootstrap check`다. Job에는 명령이나 인자를 덧붙이지 않는다. 오프라인 OCI 이미지를 다시 만들 때는 실제 매니페스트 digest와 Job의 참조를 함께 갱신하고 실행 노드에 해당 참조가 준비됐는지 확인한다.
