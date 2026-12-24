# 키 발급 청

아무 권한도 만들지 않는다. 기다리는 청의 수에는 상한이 있다. 차면 오래된 청을 밀어내지 않고 새 청을 503으로 거절한다. 밀어내면 남이 청을 쏟아 허락 직전의 청을 지울 수 있기 때문이다. 이름이 이미 쓰이는지 알리지 않는다. 인증하지 않은 쪽에 이름의 존재를 알려 주게 되기 때문이다.

## tangdown:주제

- 이 문서는 `login` 의 `StartLogin` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `모델` 은 `yongol/model` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `StartLogin 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다
- `StartLogin 이름과 주제 맞음` 은 {name: 맥락["request"]["name"], publish: 맥락["request"]["publish"], subscribe: 맥락["request"]["subscribe"]} 를 기준으로 하는 `로그인`.`WellFormed` 쓰는 규칙이다
- `StartLogin 청 있음` 은 {value: 맥락["key-requests"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다

## tangdown:사안

- `StartLogin 문 열림` 의 경우에
  1. `StartLogin 로그인 설정 있음` 은 일반 규칙이다
- `StartLogin 형식 맞음` 의 경우에
  1. `StartLogin 이름과 주제 맞음` 은 일반 규칙이다
- `StartLogin 저장됨` 의 경우에
  1. `StartLogin 청 있음` 은 일반 규칙이다

## tangdown:업무

- `StartLogin` 을 한다면
  1. `StartLogin 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  2. `StartLogin 형식 맞음` 이 아니면 {code: 400, message: "이름이나 주제의 형식이 맞지 않습니다"} 로 `error`.`Response` 한다
  3. `모델`.`KeyRequestTurn` 해서 {result: 맥락["turn"]} 에 쓴다
  4. `모델`.`KeyRequestPurge` 한다
  5. `로그인`.`Issue` 해서 {request-id: 맥락["issued"]["request-id"], request-hash: 맥락["issued"]["request-hash"], user-code: 맥락["issued"]["user-code"], verification-url: 맥락["issued"]["verification-url"]} 에 쓴다
  6. {request-hash: 맥락["issued"]["request-hash"], user-code: 맥락["issued"]["user-code"], name: 맥락["request"]["name"], publish: 맥락["request"]["publish"], subscribe: 맥락["request"]["subscribe"], key-hash: 맥락["request"]["key-hash"]} 로 `모델`.`KeyRequestCreate` 해서 {result: 맥락["key-requests"]} 에 쓴다
  7. `StartLogin 저장됨` 이 아니면 {code: 503, message: "기다리는 청이 너무 많습니다. 잠시 뒤에 다시 청하세요"} 로 `error`.`Response` 한다
  8. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  9. {request-id: 맥락["issued"]["request-id"], user-code: 맥락["issued"]["user-code"], verification-url: 맥락["issued"]["verification-url"], expires-at: 맥락["key-requests"]["expires-at"], interval: 3} 로 `response`.`JSON` 한다
