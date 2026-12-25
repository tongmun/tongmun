# 통문 공통 웹 UI

디자인팀은 이 패키지의 CSS, 표식과 PNG를 관리한다. 서비스팀은 용골의 원본 템플릿에서 필요한 컴포넌트를 선택한다. 생성된 파일은 직접 편집하지 않는다.

## 적용

Go 코드에서 `github.com/tongmun/tongmun/go/pkg/ui`를 가져와 시작할 때 한 번 `page := ui.Render(pageTemplate)`를 실행한다. `pageTemplate`은 개발자가 작성한 정적 HTML 문자열이다. 결과의 style과 script 바이트로 기존 CSP 해시를 계산한다. 사용자 입력을 템플릿에 섞지 않는다. 외부 폰트·스크립트·스타일 요청이 없으며 로고와 파비콘은 기존 `img-src data:` 안에서 표시한다.

```html
<link rel="icon" type="image/png" sizes="1254x1254" href="data:image/png;base64,{{TONGMUN_FAVICON}}">
<style>/*TONGMUN_UI*/</style>
<main class="shell">
  <header class="top">{{TONGMUN_HOME}}<small class="tm-muted">TRMan · 읽기 전용</small></header>
  <section class="tm-heading"><h1>토문 설치 현황</h1><button type="button" class="button">새로고침</button></section>
  <p class="tm-muted">전체 1 · 확인 필요 1</p>
  <article class="tm-list">
    <details open>
      <summary><b>MDMan</b><span>v1.3.2</span><span>4세대</span><em class="tm-error">등록 누락</em></summary>
      <div>메시지 등록을 확인하지 못했습니다.<p>재연결 후 상태를 확인하세요.</p></div>
    </details>
  </article>
</main>
```

홈에서는 `{{TONGMUN_HOME}}` 대신 `{{TONGMUN_BRAND}}`로 제목까지 표시한다. 내부 화면은 홈 링크와 페이지 제목을 각각 한 번 쓴다. 로고만 필요하면 `data:image/png;base64,{{TONGMUN_LOGO}}`를 쓴다. 상단 사용자 정보는 `.account`, 이메일은 `.email`, 보조기기 전용 텍스트는 `.sr-only`, 확인 버튼은 `.button.primary`를 쓴다. 업무별 데이터 조회와 버튼 동작은 각 서비스가 구현한다.

## 버전 관리

기존 Go SDK와 동일한 `go/vX.Y.Z` 태그를 따른다. 첫 수록은 기존 `go/v0.2.1` 이후의 호환 기능 추가다. 출시 전에는 빌드 전용 모듈에서 `replace github.com/tongmun/tongmun/go => <통문 저장소 절대경로>/go`로 검증한다. 개인 경로는 커밋하지 않는다. 변경 시 `go test ./pkg/ui`와 소비 서비스의 렌더링·CSP 검사를 실행한다.
