# 비공개 통문 설치 입력

이 오버레이는 기존 개발용 명세를 바탕으로 두 서비스를 ClusterIP로 한정한다. GateMan 전용 파드에서 오는 8444 연결만 수신 정책으로 허용한다. NetworkPolicy를 집행하는 CNI가 필요하다. 외부망을 열지 않는다.

- 통문 0.2.0을 용골 v11로 생성하고 Linux amd64 정적 바이너리를 비루트 scratch OCI 이미지에 넣은 다이제스트를 고정했다. `registry.invalid` 참조는 공개 이미지가 아니다. 동일한 이미지를 대상 노드에 사전 준비하고 다이제스트를 확인한다. 이미지가 없으면 파드가 시작하지 않는다.
- `kubectl kustomize k8s/tongmun-init` 결과를 신뢰한 배포 담당자가 오프라인에서 검토한 뒤 `v1/List`의 items로 묶어 `tongmun/k8s/init.json`에 넣는다. 이름이 같은 기존 개발용 NodePort는 자동 변경하지 않는다.
- `trust-bootstrap`은 `tongmun-admins.emails`의 최초 등록만 맡는다. 기존 로그인 설정 `tongmun-login`과 허가된 서비스 목록 `tongmun-services.services`, PostgreSQL 접속용 `tongmun-db.pgpass`가 필요하다. `tongmun-login`의 계정 목록과 최초 관리자는 일치해야 한다. 서비스 목록은 실제 승인한 FrontMan과 TRMan의 내부 주소, 개인별 허용 범위에 한정한다.
- `tongmun-server-tls`, `tongmun-delegation-tls` 및 `tongmun-client-ca.client-ca.crt`가 필요하다. `tongmun-msgman-ca`, `tongmun-postgres-ca`, `tongmun-web-ca` ConfigMap은 각각 `ca.crt`를 제공한다. MsgMan의 위임 지문, 인증서 DNS 이름, PostgreSQL verify-full, 실제 OAuth 설정과 통신 허용 범위를 별도로 확인한다.
- 전용 `tongmun-files` PVC의 자료는 재실행해도 유지한다. 두 인스턴스가 공유하지 않도록 Recreate를 쓴다. TCP 준비 확인은 로그인·위임·감사 성공 증명이 아니다. 실센서와 독립 감사 증거가 갖춰져야 검증 Job이 성공한다.

검증 범위는 로컬 렌더링과 합성 설치 계획, 오프라인 이미지까지다. 실제 클러스터 설치, 인증서 발급, 외부 공개는 수행하지 않았다.
