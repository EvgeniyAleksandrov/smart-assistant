FROM ghcr.io/ggml-org/whisper.cpp:main@sha256:792d6a6130fab3d39f35a0a483a64dd0c574677fd35fa60bc583eb2038a8c628

USER root
RUN mkdir -p /models && chown 65532:65532 /models
COPY public /srv/whispercpp/public
COPY entrypoint.sh /usr/local/bin/whispercpp-entrypoint
USER 65532:65532
ENTRYPOINT ["/bin/bash", "/usr/local/bin/whispercpp-entrypoint"]
