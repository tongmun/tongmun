# 배달받은 메시지의 파일 내려받기

키 확인과 승인 판정, 기록은 `중개`가 `File` 정책으로 한다.

본문은 `중개`가 만든 JSON 글자를 그대로 보낸다.

## tangdown:주제

- 이 문서는 `message` 의 `DownloadFile` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `DownloadFile` 를 한다면
  1. {publisher: 맥락["request"]["publisher"], id: 맥락["request"]["id"], file: 맥락["request"]["file"]} 로 `중개`.`DownloadFile` 해서 {body: 맥락["body"]} 에 쓴다
  2. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  3. {content: 맥락["body"], filename: "file.json", content-type: "application/json", disposition: "inline"} 로 `response`.`File` 한다
