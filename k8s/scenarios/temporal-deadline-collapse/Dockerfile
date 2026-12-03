FROM alpine:3.20
RUN adduser -D -u 10001 app
COPY faultlab-temporal-s2s /usr/local/bin/faultlab-temporal-s2s
USER 10001
ENTRYPOINT ["/usr/local/bin/faultlab-temporal-s2s"]
