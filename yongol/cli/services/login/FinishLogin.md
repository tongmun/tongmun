# 구글 로그인 마침

2단계 인증은 모든 사람에게 필수라서 여기서 나가는 토큰은 등록용이나 확인용뿐이다. 그 토큰으로는 청을 보거나 정할 수 없다.

## tangdown:주제

- 이 문서는 `login` 의 `FinishLogin` 이다

## tangdown:참조

- `관측` 은 `consumer/pkg/broker` 에서 참조한다
- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `외부` 는 `yongol/oidc` 에서 참조한다
- `mfa` 은 `yongol/mfa` 에서 참조한다
- `모델` 은 `yongol/model` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `FinishLogin 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다
- `FinishLogin 사용자 있음` 은 {value: 맥락["users"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다

## tangdown:사안

- `FinishLogin 문 열림` 의 경우에
  1. `FinishLogin 로그인 설정 있음` 은 일반 규칙이다
- `FinishLogin 저장됨` 의 경우에
  1. `FinishLogin 사용자 있음` 은 일반 규칙이다

## tangdown:업무

- `FinishLogin` 을 한다면
  1. `FinishLogin 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  2. {code: 맥락["request"]["code"], state: 맥락["request"]["state"]} 로 `외부`.`Finish` 해서 {identity: 맥락["who"]} 에 쓴다
  3. `로그인`.`NewUser` 해서 {id: 맥락["new-id"]} 에 쓴다
  4. {id: 맥락["new-id"], issuer: 맥락["who"]["issuer"], subject: 맥락["who"]["subject"], email: 맥락["who"]["email"]} 로 `모델`.`UserSignIn` 해서 {result: 맥락["users"]} 에 쓴다
  5. `FinishLogin 저장됨` 이 아니면 {code: 503, message: "사용자를 저장하지 못했습니다"} 로 `error`.`Response` 한다
  6. {claims: {id: 맥락["users"]["id"], email: 맥락["users"]["email"]}} 로 `mfa`.`Next` 해서 {next: 맥락["next"]["next"], token: 맥락["next"]["token"]} 에 쓴다
  7. {token: 맥락["next"]["token"]} 로 `관측`.`ObserveGoogle` 한다
  8. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  9. {next: 맥락["next"]["next"], token: 맥락["next"]["token"]} 로 `response`.`JSON` 한다
