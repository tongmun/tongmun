# 인증 앱 등록 확인

## tangdown:주제

- 이 문서는 `login` 의 `ConfirmTotp` 이다

## tangdown:참조

- `관측` 은 `consumer/pkg/broker` 에서 참조한다
- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `mfa` 은 `yongol/mfa` 에서 참조한다
- `인증` 은 `tangstd/auth` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `ConfirmTotp 코드 틀림` 은 {value: 맥락["mfa"]["failed"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `ConfirmTotp 실패` 의 경우에
  1. `ConfirmTotp 코드 틀림` 은 일반 규칙이다

## tangdown:업무

- `ConfirmTotp` 을 한다면
  1. `current-claim` 은 필수다
  2. {email: 맥락["current-claim"]["email"]} 로 `로그인`.`Admit` 한다
  3. {claims: 맥락["current-claim"], code: 맥락["request"]["code"]} 로 `mfa`.`Confirm` 해서 {failed: 맥락["mfa"]["failed"], backup-codes: 맥락["mfa"]["backup-codes"], claims: 맥락["mfa"]["claims"]} 에 쓴다
  4. `ConfirmTotp 실패` 면 {code: 400, message: "코드가 맞지 않습니다"} 로 `error`.`Response` 한다
  5. {claims: 맥락["mfa"]["claims"]} 로 `인증`.`IssueToken` 해서 {access-token: 맥락["token"]} 에 쓴다
  6. {token: 맥락["token"]} 로 `관측`.`ObserveMFA` 한다
  7. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  8. {backup-codes: 맥락["mfa"]["backup-codes"], access-token: 맥락["token"]} 로 `response`.`JSON` 한다
