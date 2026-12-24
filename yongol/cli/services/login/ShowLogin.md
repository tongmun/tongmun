# 청 보기

## tangdown:주제

- 이 문서는 `login` 의 `ShowLogin` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `모델` 은 `yongol/model` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `ShowLogin 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다
- `ShowLogin 청 있음` 은 {value: 맥락["key-requests"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다

## tangdown:사안

- `ShowLogin 문 열림` 의 경우에
  1. `ShowLogin 로그인 설정 있음` 은 일반 규칙이다
- `ShowLogin 아는 청` 의 경우에
  1. `ShowLogin 청 있음` 은 일반 규칙이다

## tangdown:업무

- `ShowLogin` 을 한다면
  1. `current-claim` 은 필수다
  2. `ShowLogin 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  3. {email: 맥락["current-claim"]["email"]} 로 `로그인`.`Admit` 한다
  4. {user-code: 맥락["request"]["user-code"]} 로 `모델`.`KeyRequestShow` 해서 {result: 맥락["key-requests"]} 에 쓴다
  5. `ShowLogin 아는 청` 이 아니면 {code: 404, message: "그런 확인 코드의 청이 없습니다"} 로 `error`.`Response` 한다
  6. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  7. {user-code: 맥락["key-requests"]["user-code"], name: 맥락["key-requests"]["name"], publish: 맥락["key-requests"]["publish"], subscribe: 맥락["key-requests"]["subscribe"], expires-at: 맥락["key-requests"]["expires-at"], status: 맥락["key-requests"]["state"]} 로 `response`.`JSON` 한다
