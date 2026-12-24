# 통문 서버 이미지 (linux/amd64).
# 빌드 문맥에 미리 빌드한 정적 실행 파일 artifacts/backend/tongmun이 있어야 한다.
# 만드는 법은 README의 "Kubernetes에 올리기"에 있다.
# 로그인할 때 구글의 인증서를 검증하려면 루트 인증서가 필요하다.
FROM alpine:3.21 AS certs

FROM scratch
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY artifacts/backend/tongmun /tongmun
USER 65532:65532
EXPOSE 8443 8444
ENTRYPOINT ["/tongmun"]
CMD ["serve"]
