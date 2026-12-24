# 구글 로그인 시작

## tangdown:주제

- 이 문서는 `login` 의 `Login` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `외부` 는 `yongol/oidc` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:규칙

- `Login 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다

## tangdown:사안

- `Login 문 열림` 의 경우에
  1. `Login 로그인 설정 있음` 은 일반 규칙이다

## tangdown:업무

- `Login` 을 한다면
  1. `Login 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  2. `외부`.`Start` 해서 {location: 맥락["location"]} 에 쓴다
  3. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  4. {location: 맥락["location"]} 로 `response`.`Redirect` 한다
