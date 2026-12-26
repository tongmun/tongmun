# 최초 관리자와 통문 신뢰 설정

`init.json`은 비공개 설치 묶음의 신뢰 구성 원본이다. `tongmun`과 `trman` 네임스페이스가 먼저 있어야 한다. 배포할 때는 검증 담당자의 `../verify-bootstrap/` 자원과 한 번씩만 합쳐 `trust/k8s/init.json`에 담는다. 검증 Job은 설치가 끝난 뒤 실행한다.

## 실행 전 확인

- 새 관리자 한 명의 소문자 이메일을 검토한다. 승인 후 `tongctl init`이 최초 등록 Job에만 `TONGMUN_INIT_ADMIN`을 주입한다. 원본 목록에는 값을 넣지 않는다. Job 조회 권한과 감사 로그를 제한한다. Job 명세의 환경에 이메일이 존재하므로 원문을 출력하거나 배포 파일에 저장하지 않는다.
- 기존 `tongmun-login`의 `TONGMUN_OIDC_ALLOWED_EMAILS`가 있으면 같은 단일 이메일이어야 한다. Job은 이 키만 참조하고 기존 로그인 비밀·인증서·데이터베이스를 변경하지 않는다. OIDC 설정 전체와 2단계 인증은 별도 선행 조건이다. 허용 목록만으로 로그인할 수 없다.
- 전용 계정 `tongmun/trust-bootstrap`의 투영 토큰과 클러스터 CA만 사용한다. API 서버와 DNS 이외로 송신할 필요가 없다. 기본 NetworkPolicy에는 DNS만 열어 두었다. API 서버의 실제 주소·포트와 CNI 동작을 확인한 후 해당 파드에 한정한 송신 정책을 별도 제공해야 한다.
- 두 네임스페이스의 Role은 이름이 정해진 관리자 Secret 하나의 get과 생성만 허용한다. RBAC의 create는 이름 제한이 불가능하므로 전용 계정에만 작동하는 ValidatingAdmissionPolicy와 Deny Binding이 적용되고 검증된 뒤에만 RoleBinding과 Job을 허용한다. 설치 이후 해당 계정으로 파드를 임의 기동할 수 없도록 네임스페이스 쓰기 권한을 제한한다.

## 재실행과 보존

처음에 `tongmun/tongmun-admins`와 `trman/trman-admins`를 모두 대조한다. 없는 곳만 이 순서로 Opaque Secret의 `emails` 키 하나를 생성한다. 각 단계가 끝날 때 실제 값을 다시 대조한다. 이미 내용이 같으면 쓰지 않으며 값이나 형식이 다르거나 삭제 중이면 실패한다. 경합으로 생성이 거절돼도 관측 결과가 같아야 성공한다. 두 네임스페이스를 묶은 원자적 변경은 아니므로 부분 실패 후 동일한 승인으로 다시 시도한다. 실패한 기존 Job을 자동으로 삭제하거나 바꾸지 않는다. 재실행 전에 기존 Job 상태를 확인하고 필요하면 별도 승인된 복구 절차를 사용한다.

통문은 `tongmun-admins.emails`를 로그인 허용 목록과 연결하고 TRMan은 `trman-admins.emails`를 관리자 목록으로 읽는다. 등록 완료는 통문의 로그인·권한 위임 검증 완료와 구별한다. 기존 사용자·로그인 설정이 다르면 운영자가 변경을 검토할 때까지 중단한다.

## 인증서 발급 위임

| 대상 | 사전에 승인한 네임스페이스 Issuer | Certificate | 생성할 Secret | 신원 |
|---|---|---|---|---|
| 통문 서버 | `tongmun` | `tongmun-server` | `tongmun-server-tls` | ServerAuth, `tongmun.tongmun.svc`와 `tongmun-https.tongmun.svc` |
| 통문 위임 | `tongmun-delegation` | `tongmun-delegation` | `tongmun-delegation-tls` | ClientAuth, `spiffe://tongmun.com/ns/tongmun/sa/tongmun` |

두 Issuer는 `tongmun` 네임스페이스에 미리 준비한다. 각 Secret은 `tls.crt`와 `tls.key`를 제공한다. 클라이언트를 검증할 CA는 별도 ConfigMap `tongmun-client-ca`의 `client-ca.crt`로 제공한다. 기존 `tongmun-tls`와 `tongmun-pki`는 건드리지 않는다. 신규 Certificate를 만들기 전에 대상 Secret이 이미 있으면 설치를 중단한다. 기존 Certificate는 발급자·대상·신원·용도·소유권이 일치하는 경우에만 그대로 둔다. 기존 Secret을 임의로 인수하지 않는다. 갱신 시 개인키가 바뀔 수 있으므로 위임 인증서 지문을 고정한 수신자는 승인된 지문 교체와 재접속 절차가 필요하다.

## 고급 3의 CertMan 신원

고급 3에서 CertMan을 설치해도 `trust-bootstrap`의 두 관리자 Secret과 RBAC 범위는 그대로 둔다. 이 Job에는 CertMan의 CA, 개인키, MsgMan DB 접근 권한을 제공하지 않는다.

설치기가 고급 3에만 준비할 별도 신원은 `spiffe://tongmun.com/ns/certman/sa/certman`이다. CertMan은 `certman` 네임스페이스의 `certman-client-tls`와 `certman-msgman-ca`를 사용해 MsgMan 내부 WSS에 직접 연결한다. 인스턴스 `certman`의 `certman.status` 발행 전용 승인과 빈 구독 목록은 MsgMan의 `sql-bootstrap`에서 검증해야 한다. 관리자 등록 성공만으로 이 연결이나 발행을 확인할 수 없다.

## 오프라인 산출물

용골 프로젝트는 `yongol/`에 있다. 용골 검사 후 새 출력 폴더로 생성해 `artifacts/backend`에서 `go test -race ./pkg/bootstrap`을 실행한다. `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o trust-bootstrap ./cmd/trust-bootstrap`으로 만든 단일 바이너리를 사용한다. 전용 scratch 이미지의 사용자와 고정 진입점은 Dockerfile을 따른다. Kubernetes 명령과 인수를 덮어쓰지 않는다.

실제 오프라인 OCI 레이아웃은 `trust/oci/trust-bootstrap/`에 보관한다. 단일 USTAR 레이어의 실행 파일은 `trust-bootstrap`, 모드 0555, uid·gid·mtime은 0이다. 현재 명세의 이미지 참조는 이 레이아웃의 실제 manifest digest다. 다른 빌드로 변경할 때는 검증한 실제 digest와 배포 목록 해시를 함께 갱신한다. `registry.invalid`는 내부 이미지 식별용이며 네트워크에서 내려받지 않는다. 모든 대상 노드의 런타임에 일치하는 이미지를 별도 승인 절차로 미리 준비한다.

모의 API와 오프라인 파일만 시험했다. 실제 정책 집행·인증서 발급 및 갱신·클러스터 연결·로그인·권한 위임은 설치 전 별도 검증이 필요하다.
