FROM alpine:3.20
RUN adduser -D -u 10001 app
COPY faultlab-raftnode /usr/local/bin/faultlab-raftnode
USER 10001
EXPOSE 8300 2112
ENTRYPOINT ["/usr/local/bin/faultlab-raftnode"]
