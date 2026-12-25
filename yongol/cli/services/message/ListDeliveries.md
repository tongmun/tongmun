# 쌓인 배달 조회

구형 HTTPS 경로의 입력 계약이다. 인증된 요청도 원장에 접근하지 않고 503으로 끝낸다. 현재 메시지 처리는 WSS로 연결한 MsgMan이 맡는다.

## tangdown:주제

- 이 문서는 `message` 의 `ListDeliveries` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ListDeliveries` 를 한다면
  1. {request: 맥락["request"]} 로 `중개`.`Deliveries` 해서 {body: 맥락["body"]} 에 쓴다
  2. {content: 맥락["body"], filename: "deliveries.json", content-type: "application/json", disposition: "inline"} 로 `response`.`File` 한다
