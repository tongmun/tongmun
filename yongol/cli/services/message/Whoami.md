# 키의 이름과 허락된 주제

키 확인과 승인 판정, 기록은 `중개`가 wss와 같은 정책으로 한다.

## tangdown:주제

- 이 문서는 `message` 의 `Whoami` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:규칙

- `만료 시각 있음` 은 {value: 맥락["expires-at"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다

## tangdown:사안

- `시한 있음` 의 경우에
  1. `만료 시각 있음` 은 일반 규칙이다

## tangdown:업무

- `Whoami` 를 한다면
  1. `중개`.`Whoami` 해서 {name: 맥락["name"], actor-kind: 맥락["actor-kind"], publish: 맥락["publish"], subscribe: 맥락["subscribe"], expires-at: 맥락["expires-at"]} 에 쓴다
  2. `시한 있음` 이면 {name: 맥락["name"], actor-kind: 맥락["actor-kind"], publish: 맥락["publish"], subscribe: 맥락["subscribe"], expires-at: 맥락["expires-at"]} 로 `response`.`JSON` 한다
  3. `시한 있음` 이 아니면 {name: 맥락["name"], actor-kind: 맥락["actor-kind"], publish: 맥락["publish"], subscribe: 맥락["subscribe"]} 로 `response`.`JSON` 한다
