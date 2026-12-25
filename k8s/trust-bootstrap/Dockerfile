FROM scratch
COPY artifacts/backend/trust-bootstrap /trust-bootstrap
USER 65532:65532
ENTRYPOINT ["/trust-bootstrap", "register"]
