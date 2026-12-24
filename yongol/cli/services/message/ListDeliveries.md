# 쌓인 배달 조회

키 확인과 승인 판정, 기록은 `중개`가 wss와 같은 정책으로 한다.

본문은 `중개`가 만든 JSON 글자를 그대로 보낸다. 값으로 풀어 다시 쓰면 payload의 큰 정수와 소수 표기가 바뀐다.

## tangdown:주제

- 이 문서는 `message` 의 `ListDeliveries` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ListDeliveries` 를 한다면
  1. {request: 맥락["request"]} 로 `중개`.`Deliveries` 해서 {body: 맥락["body"]} 에 쓴다
  2. {content: 맥락["body"], filename: "deliveries.json", content-type: "application/json", disposition: "inline"} 로 `response`.`File` 한다
