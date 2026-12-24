# 로그인 시작

용골은 https 계약이 있으면 `Login`의 속도 제한을 요구한다. 로그인을 넣기 전까지 이 자리는 503으로 답한다.

## tangdown:주제

- 이 문서는 `login` 의 `Login` 이다

## tangdown:참조

- `error` 은 `tangstd/errors` 에서 참조한다

## tangdown:업무

- `Login` 을 한다면
  1. {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
