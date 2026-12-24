# 청의 상태

## tangdown:주제

- 이 문서는 `login` 의 `PollLogin` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `모델` 은 `yongol/model` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `PollLogin 청 있음` 은 {value: 맥락["key-requests"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다

## tangdown:사안

- `PollLogin 아는 청` 의 경우에
  1. `PollLogin 청 있음` 은 일반 규칙이다

## tangdown:업무

- `PollLogin` 을 한다면
  1. {request-id: 맥락["request"]["request-id"]} 로 `로그인`.`Digest` 해서 {request-hash: 맥락["asked"]} 에 쓴다
  2. {request-hash: 맥락["asked"]} 로 `모델`.`KeyRequestPoll` 해서 {result: 맥락["key-requests"]} 에 쓴다
  3. `PollLogin 아는 청` 이 아니면 {code: 404, message: "그런 청이 없습니다"} 로 `error`.`Response` 한다
  4. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  5. {status: 맥락["key-requests"]["state"], name: 맥락["key-requests"]["name"]} 로 `response`.`JSON` 한다
