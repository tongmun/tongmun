# 로컬에 둔 파일의 내용 주기

파일을 로컬에 둘 때만 쓴다. 키 확인과 승인 판정은 `중개`가 `DownloadFile`과 똑같이 한다. 내용은 서버가 폴더에서 흘려보낸다. `path`는 서버 안에서만 쓰고 응답에 싣지 않는다.

## tangdown:주제

- 이 문서는 `message` 의 `ReadFile` 이다

## tangdown:참조

- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `response` 는 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ReadFile` 를 한다면
  1. {publisher: 맥락["request"]["publisher"], id: 맥락["request"]["id"], file: 맥락["request"]["file"]} 로 `중개`.`ReadFile` 해서 {path: 맥락["path"]} 에 쓴다
  2. {name: "Cache-Control", value: "no-store"} 로 `response`.`Header` 한다
  3. {path: 맥락["path"], filename: "file", content-type: "application/octet-stream", disposition: "attachment"} 로 `response`.`File` 한다
