# 메시지 발행

키 확인과 승인 판정, 기록은 `중개`가 wss와 같은 정책으로 한다.

## tangdown:주제

- 이 문서는 `message` 의 `PublishMessage` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `PublishMessage` 를 한다면
  1. {request: 맥락["request"]} 로 `중개`.`Publish` 해서 {status: 맥락["status"], publisher: 맥락["publisher"], id: 맥락["id"]} 에 쓴다
  2. {status: 맥락["status"], publisher: 맥락["publisher"], id: 맥락["id"]} 로 `response`.`JSON` 한다
