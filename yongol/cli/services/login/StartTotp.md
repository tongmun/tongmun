# 인증 앱 등록 시작

## tangdown:주제

- 이 문서는 `login` 의 `StartTotp` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `mfa` 은 `yongol/mfa` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `StartTotp 이미 켜짐` 은 {value: 맥락["mfa"]["enabled"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `StartTotp 등록됨` 의 경우에
  1. `StartTotp 이미 켜짐` 은 일반 규칙이다

## tangdown:업무

- `StartTotp` 을 한다면
  1. `current-claim` 은 필수다
  2. {email: 맥락["current-claim"]["email"]} 로 `로그인`.`Admit` 한다
  3. {claims: 맥락["current-claim"]} 로 `mfa`.`Start` 해서 {enabled: 맥락["mfa"]["enabled"], secret: 맥락["mfa"]["secret"], otpauth-uri: 맥락["mfa"]["otpauth-uri"]} 에 쓴다
  4. `StartTotp 등록됨` 이면 {code: 409, message: "2단계 인증이 이미 등록돼 있습니다"} 로 `error`.`Response` 한다
  5. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  6. {secret: 맥락["mfa"]["secret"], otpauth-uri: 맥락["mfa"]["otpauth-uri"]} 로 `response`.`JSON` 한다
