# 비공개 통문 설치 입력

이 오버레이는 기존 개발용 명세를 바탕으로 두 서비스를 ClusterIP로 한정한다. GateMan 전용 파드에서 오는 8444 연결만 수신 정책으로 허용한다. NetworkPolicy를 집행하는 CNI가 필요하다. 외부망을 열지 않는다.

- 통문 0.2.0을 용골 v11로 생성하고 Linux amd64 정적 바이너리를 비루트 scratch OCI 이미지에 넣은 다이제스트를 고정했다. `registry.invalid` 참조는 공개 이미지가 아니다. 동일한 이미지를 대상 노드에 사전 준비하고 다이제스트를 확인한다. 이미지가 없으면 파드가 시작하지 않는다.
- `kubectl kustomize k8s/tongmun-init` 결과를 신뢰한 배포 담당자가 오프라인에서 검토한 뒤 `v1/List`의 items로 묶어 `tongmun/k8s/init.json`에 넣는다. 이름이 같은 기존 개발용 NodePort는 자동 변경하지 않는다.
- `trust-bootstrap`은 `tongmun-admins.emails`의 최초 등록만 맡는다. 기존 로그인 설정 `tongmun-login`과 허가된 서비스 목록 `tongmun-services.services`, PostgreSQL 접속용 `tongmun-db.pgpass`가 필요하다. `tongmun-login`의 계정 목록과 최초 관리자는 일치해야 한다. 서비스 목록은 실제 승인한 FrontMan과 TRMan의 내부 주소, 개인별 허용 범위에 한정한다.
- `tongmun-server-tls`, `tongmun-delegation-tls` 및 `tongmun-client-ca.client-ca.crt`가 필요하다. `tongmun-msgman-ca`, `tongmun-postgres-ca`, `tongmun-web-ca` ConfigMap은 각각 `ca.crt`를 제공한다. MsgMan의 위임 지문, 인증서 DNS 이름, PostgreSQL verify-full, 실제 OAuth 설정과 통신 허용 범위를 별도로 확인한다.
- 전용 `tongmun-files` PVC의 자료는 재실행해도 유지한다. 두 인스턴스가 공유하지 않도록 Recreate를 쓴다. TCP 준비 확인은 로그인·위임·감사 성공 증명이 아니다. 실센서와 독립 감사 증거가 갖춰져야 검증 Job이 성공한다.

## RoleMan 연동 사전 조건

- `tongmun` 네임스페이스에 전용 Secret `tongmun-roleman-tls`의 `ca.crt`, `tls.crt`, `tls.key`와 ConfigMap `tongmun-roleman-routes`를 사전 준비한다. Secret과 ConfigMap은 이 오버레이에서 발급하거나 덮어쓰지 않는다. 없으면 볼륨이 준비되지 않아 통문 파드가 시작하지 못한다.
- CA는 RoleMan 서버를 검증한다. 클라이언트 인증서의 CN과 유일한 DNS SAN은 모두 `tongmun`이어야 한다. 통문에서 `roleman.roleman.svc:8443`으로 통신할 수 있어야 한다. 이 오버레이는 외부 수신 범위를 넓히지 않는다.
- ConfigMap의 키는 용골의 실제 서비스별 `authz.json`을 담은 `frontman.json`, `roleman.json`, `trman.json`, `tongmun.json` 및 등록 서비스별 파일 이름이다. 파일과 서버 이미지가 같은 명세 판에서 생성됐는지 확인한다. 최초 관리자에게 FrontMan 홈과 RoleMan 관리 화면·조회·저장에 필요한 작업을 미리 부여하고, 설치 검증에 필요한 TRMan 카탈로그 권한도 확인한다. 서비스 목록과 RoleMan 정책이 모두 허용해야 한다.
- RoleMan 기동과 정책 초기화는 이 오버레이가 수행하지 않는다. 필수 작업 목록이나 인가가 없으면 정상 접근이 막혀 설치 실증도 끝나지 않는다. 기존 고정 이미지와 오프라인 묶음에는 이번 소스 변경이 들어 있지 않다. 새 이미지와 다이제스트, 렌더링 결과를 함께 갱신한 뒤 사용한다. [통문 인가 계약](../../README.md#외부-요청과-roleman-인가)을 따른다.

검증 범위는 로컬 렌더링과 합성 설치 계획, 기존 오프라인 이미지까지다. 실제 클러스터 설치, 인증서 발급, 외부 공개는 수행하지 않았다.

### 로컬 관리자용 읽기 화면

설치 묶음은 기존 네 파일에 아래 용골 산출물을 추가한다. 각 서비스의 실제 빌드에서 생성한 `artifacts/authz.json`을 해당 키에 그대로 넣는다. 서비스 목록은 로컬 설치에서만 확장한다.

| ConfigMap 키 | 통문에서 받는 요청 | 작업 | 클러스터 내부 주소 |
|---|---|---|---|
| `auditman.json` | `GET /auditman/` | `AuditPage` | `http://auditman.auditman.svc:8080` |
| `gateman.json` | `GET /gateman/` | `ReadPage` | `http://gateman.gateman.svc:8080` |
| `msgman.json` | `GET /msgman/` | `StatusPage` | `http://msgman.msgman.svc:8080` |

통문은 기동 시 `tongmun-services`를 읽는다. 등록만으로 접근 권한이 생기지 않는다. RoleMan은 로컬 세션과 승인한 작업을 함께 확인한다. 원격 관리자에게 같은 화면을 자동 허용하지 않는다.

기본 통문 NetworkPolicy는 수신만 제한한다. 별도 송신 제한을 적용한 환경에서는 통문 파드가 각 내부 서비스의 TCP 8080으로 연결할 수 있는지 확인한다. 각 서비스의 수신 정책은 통문 네임스페이스의 통문 파드만 해당 포트로 받는다. 이 포트는 외부로 공개하지 않는다.

통문 파드 교체 후 `tongctl mode`에서 화면 연결이 끊겼다고 표시하면 `tongctl mode local`에서 기존 포트를 다시 선택한다.
