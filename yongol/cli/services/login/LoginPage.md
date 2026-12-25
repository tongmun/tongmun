# 로그인 화면

화면은 언제나 같은 문서다. 청의 내용도 토큰도 담지 않는다. 화면이 로그인한 뒤에 따로 받아 온다.

기기 확인 주소에는 통문이 발급한 확인 코드만 들어간다. 구글의 성공과 취소 응답은 state가 있고, code와 error 가운데 하나가 있다. 이 단계는 주소 형식만 확인한다. 로그인 완료 단계에서 쿠키의 state와 대조하고 구글의 응답을 검증한다.

## tangdown:주제

- 이 문서는 `login` 의 `LoginPage` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `error` 은 `tangstd/errors` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다
- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `LoginPage 로그인 설정 있음` 은 `로그인`.`Open` 쓰는 규칙이다

- `LoginPage 입력 있음` 은 {value: 맥락["query"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다
- `LoginPage 둘 이상` 은 {value: 맥락["query"], max: 1} 를 기준으로 하는 `비교`.`CountExceeds` 쓰는 규칙이다
- `LoginPage 기기 코드 형식` 은 {value: 맥락["query"]["user-code"], pattern: "^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$"} 를 기준으로 하는 `비교`.`MatchesPattern` 쓰는 규칙이다
- `LoginPage 상태 없음` 은 {value: 맥락["query"]["state"]} 를 기준으로 하는 `비교`.`IsEmpty` 쓰는 규칙이다
- `LoginPage 승인 코드 있음` 은 {value: 맥락["query"]["code"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다
- `LoginPage 오류 있음` 은 {value: 맥락["query"]["error"]} 를 기준으로 하는 `비교`.`IsNotEmpty` 쓰는 규칙이다
- `LoginPage 기기 코드 포함` 은 {value: 맥락["query"], key: "user-code"} 를 기준으로 하는 `비교`.`HasKey` 쓰는 규칙이다
- `LoginPage 승인 코드 포함` 은 {value: 맥락["query"], key: "code"} 를 기준으로 하는 `비교`.`HasKey` 쓰는 규칙이다
- `LoginPage 오류 포함` 은 {value: 맥락["query"], key: "error"} 를 기준으로 하는 `비교`.`HasKey` 쓰는 규칙이다
- `LoginPage 오류 설명 포함` 은 {value: 맥락["query"], key: "error-description"} 를 기준으로 하는 `비교`.`HasKey` 쓰는 규칙이다
- `LoginPage 오류 주소 포함` 은 {value: 맥락["query"], key: "error-uri"} 를 기준으로 하는 `비교`.`HasKey` 쓰는 규칙이다
- `LoginPage 주소 후보` 는 {value: true} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `LoginPage 문 열림` 의 경우에
  1. `LoginPage 로그인 설정 있음` 은 일반 규칙이다

- `LoginPage 기기 확인` 의 경우에
  1. `LoginPage 기기 코드 형식` 은 일반 규칙이다
  2. `LoginPage 둘 이상` 은 예외 규칙이다
  3. `LoginPage 둘 이상` 이면 `LoginPage 기기 코드 형식` 무효다
- `LoginPage 구글 승인` 의 경우에
  1. `LoginPage 승인 코드 있음` 은 일반 규칙이다
  2. `LoginPage 상태 없음` 은 예외 규칙이다
  3. `LoginPage 기기 코드 포함` 은 예외 규칙이다
  4. `LoginPage 오류 포함` 은 예외 규칙이다
  5. `LoginPage 오류 설명 포함` 은 예외 규칙이다
  6. `LoginPage 오류 주소 포함` 은 예외 규칙이다
  7. `LoginPage 상태 없음` 이면 `LoginPage 승인 코드 있음` 무효다
  8. `LoginPage 기기 코드 포함` 이면 `LoginPage 승인 코드 있음` 무효다
  9. `LoginPage 오류 포함` 이면 `LoginPage 승인 코드 있음` 무효다
  10. `LoginPage 오류 설명 포함` 이면 `LoginPage 승인 코드 있음` 무효다
  11. `LoginPage 오류 주소 포함` 이면 `LoginPage 승인 코드 있음` 무효다
- `LoginPage 구글 취소` 의 경우에
  1. `LoginPage 오류 있음` 은 일반 규칙이다
  2. `LoginPage 상태 없음` 은 예외 규칙이다
  3. `LoginPage 기기 코드 포함` 은 예외 규칙이다
  4. `LoginPage 승인 코드 포함` 은 예외 규칙이다
  5. `LoginPage 상태 없음` 이면 `LoginPage 오류 있음` 무효다
  6. `LoginPage 기기 코드 포함` 이면 `LoginPage 오류 있음` 무효다
  7. `LoginPage 승인 코드 포함` 이면 `LoginPage 오류 있음` 무효다
- `LoginPage 주소 일치` 의 경우에
  1. `LoginPage 주소 후보` 는 일반 규칙이다
  2. `LoginPage 입력 있음` 은 예외 규칙이다
  3. `LoginPage 기기 확인 주소` 는 `LoginPage 기기 확인` 판정 쓰는 예외 규칙이다
  4. `LoginPage 구글 승인 주소` 는 `LoginPage 구글 승인` 판정 쓰는 예외 규칙이다
  5. `LoginPage 구글 취소 주소` 는 `LoginPage 구글 취소` 판정 쓰는 예외 규칙이다
  6. `LoginPage 입력 있음` 이면 `LoginPage 주소 후보` 무효다
  7. `LoginPage 기기 확인 주소` 이면 `LoginPage 입력 있음` 무효다
  8. `LoginPage 구글 승인 주소` 이면 `LoginPage 입력 있음` 무효다
  9. `LoginPage 구글 취소 주소` 이면 `LoginPage 입력 있음` 무효다

## tangdown:업무

- `LoginPage` 을 한다면
  1. `LoginPage 문 열림` 이 아니면 {code: 503, message: "로그인이 설정되지 않았습니다"} 로 `error`.`Response` 한다
  2. `LoginPage 주소 일치` 가 아니면 {code: 400, message: "로그인 주소 형식이 맞지 않습니다"} 로 `error`.`Response` 한다
  3. `로그인`.`Page` 해서 {content: 맥락["page"]["content"], policy: 맥락["page"]["policy"]} 에 쓴다
  4. {name: "Content-Security-Policy", value: 맥락["page"]["policy"]} 로 `response`.`Header` 한다
  5. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  6. {content: 맥락["page"]["content"], filename: "login.html", content-type: "text/html; charset=utf-8", disposition: "inline"} 로 `response`.`File` 한다
