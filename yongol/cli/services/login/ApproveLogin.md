# 청 허락

판정은 `policy`의 `Login`이 한다. 상태를 바꾸는 쓰기와 키를 만드는 쓰기는 `로그인`.`Approve`의 트랜잭션 하나에서 한다.

## tangdown:주제

- 이 문서는 `login` 의 `ApproveLogin` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:규칙

- `ApproveLogin 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다

## tangdown:사안

- `ApproveLogin 문 열림` 의 경우에
  1. `ApproveLogin 로그인 설정 있음` 은 일반 규칙이다

## tangdown:업무

- `ApproveLogin` 을 한다면
  1. `current-claim` 은 필수다
  2. `ApproveLogin 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  3. {user-code: 맥락["request"]["user-code"], user-id: 맥락["current-claim"]["id"], email: 맥락["current-claim"]["email"]} 로 `로그인`.`Approve` 해서 {status: 맥락["decided"]["status"], name: 맥락["decided"]["name"]} 에 쓴다
  4. {status: 맥락["decided"]["status"], name: 맥락["decided"]["name"]} 로 `response`.`JSON` 한다
