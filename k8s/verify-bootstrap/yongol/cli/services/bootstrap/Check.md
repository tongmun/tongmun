# 비공개 설치 검증

GateMan을 거친 통문 경로가 정상이어야 실감사 확인을 시작한다. 구성요소별 비식별 성공 근거가 없으면 AuditMan은 준비 응답을 주지 않는다.

첫 설치 전용 빌드는 로그인 비활성과 무인증 접근 차단, 감사맨의 사전 점검 왕복만 확인한다. 성공하더라도 실감사 결과인 `verified`는 거짓이다.

## tangdown:주제

- 이 문서는 `bootstrap` 의 `Check` 이다

## tangdown:참조

- `점검` 은 `consumer/pkg/verify` 에서 참조한다
- `응답` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `Check` 를 한다면
  1. `점검`.`Gateway` 한다
  2. `점검`.`Audit` 해서 {verified: 맥락["result"]["verified"]} 에 쓴다
  3. {verified: 맥락["result"]["verified"]} 로 `응답`.`JSON` 한다
