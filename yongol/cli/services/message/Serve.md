# 승인된 토문의 메시지 중개

두 문은 모두 용골이 생성한 서버가 연다. `중개`는 저장소를 갖추고 듣는 주소와 연결의 승인·배달을 서버에 건다. 두 문은 같은 저장소와 같은 정책을 쓴다. `TONGMUN_URL`이 루프백 평문이면 https 문은 열지 않는다.

## tangdown:주제

- 이 문서는 `message` 의 `Serve` 이다

## tangdown:참조

- `로그인` 은 `consumer/pkg/login` 에서 참조한다
- `중개` 는 `consumer/pkg/broker` 에서 참조한다
- `서버` 는 `yongol/serve` 에서 참조한다

## tangdown:업무

- `Serve` 를 한다면
  1. `중개`.`Open` 한다
  2. `로그인`.`Prepare` 한다
  3. `서버`.`Run` 한다
  4. `중개`.`Close` 한다
