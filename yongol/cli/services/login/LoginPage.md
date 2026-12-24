# 로그인 화면

화면은 언제나 같은 문서다. 청의 내용도 토큰도 담지 않는다. 화면이 로그인한 뒤에 따로 받아 온다.

## tangdown:주제

- 이 문서는 `login` 의 `LoginPage` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:규칙

- `LoginPage 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다

## tangdown:사안

- `LoginPage 문 열림` 의 경우에
  1. `LoginPage 로그인 설정 있음` 은 일반 규칙이다

## tangdown:업무

- `LoginPage` 을 한다면
  1. `LoginPage 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  2. `로그인`.`Page` 해서 {content: 맥락["page"]["content"], policy: 맥락["page"]["policy"]} 에 쓴다
  3. {name: "Content-Security-Policy", value: 맥락["page"]["policy"]} 로 `response`.`Header` 한다
  4. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  5. {content: 맥락["page"]["content"], filename: "login.html", content-type: "text/html; charset=utf-8", disposition: "inline"} 로 `response`.`File` 한다
