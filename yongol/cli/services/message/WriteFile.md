# 로컬에 둘 파일의 조각 받기

파일을 로컬에 둘 때만 쓴다. 키 확인과 승인 판정, 기록은 `중개`가 조각마다 `File` 정책으로 한다. 본문은 `중개`가 요청에서 받은 그대로 읽는다.

## tangdown:주제

- 이 문서는 `message` 의 `WriteFile` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `WriteFile` 를 한다면
  1. {file: 맥락["request"]["file"], offset: 맥락["request"]["offset"]} 로 `중개`.`WriteFile` 해서 {body: 맥락["body"]} 에 쓴다
  2. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  3. {content: 맥락["body"], filename: "file.json", content-type: "application/json", disposition: "inline"} 로 `response`.`File` 한다
