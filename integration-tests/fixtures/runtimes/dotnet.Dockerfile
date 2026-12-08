ARG RUNTIME_BASE=mcr.microsoft.com/dotnet/runtime@sha256:de0fd88b573b73c9d877cc7585840b363590361045d3c55d02228486c83671a4
FROM docker.io/library/busybox@sha256:80e38f9a1b39188b8bdb28879178edb322a4402b081a9aedda1924609decd6f6 AS test-tools
FROM ${RUNTIME_BASE}
COPY --from=test-tools /bin/ /bin/
ENV PATH="/usr/local/bin:/usr/bin:/bin" HOME="/home/app" APP_UID="65532"
USER 65532:65532
