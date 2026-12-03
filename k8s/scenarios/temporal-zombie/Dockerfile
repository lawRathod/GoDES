FROM alpine:3.20
RUN adduser -D -u 10001 app
COPY faultlab-temporal-downstream /usr/local/bin/faultlab-temporal-downstream
COPY faultlab-temporal-zombie /usr/local/bin/faultlab-temporal-zombie
USER 10001
