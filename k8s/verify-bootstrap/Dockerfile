FROM scratch
COPY artifacts/backend/verify-bootstrap /verify-bootstrap
USER 65532:65532
ENTRYPOINT ["/verify-bootstrap","check"]
