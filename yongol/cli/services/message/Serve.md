# 승인된 토문의 메시지 중개

WebSocket 문은 `중개`가, https 문은 용골이 생성한 서버가 연다. 두 문은 같은 저장소와 같은 정책을 쓴다.

## tangdown:주제

- 이 문서는 `message` 의 `Serve` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `서버` 는 `yongol/serve` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `https 설정됨` 은 {value: 맥락["https"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `https 문 열림` 의 경우에
  1. `https 설정됨` 은 일반 규칙이다

## tangdown:업무

- `Serve` 를 한다면
  1. `중개`.`Open` 해서 {https: 맥락["https"]} 에 쓴다
  2. `https 문 열림` 이면 `로그인`.`Prepare` 한다
  3. `https 문 열림` 이면 `서버`.`Run` 한다
  4. `중개`.`Wait` 한다
