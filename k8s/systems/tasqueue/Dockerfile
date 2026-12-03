FROM alpine:3.20

# The binary is static, so no libc is needed; alpine is chosen because it is already on the lab machine and
# because `wget`/`sh` being present makes `kubectl exec` debugging possible without a sidecar.
RUN adduser -D -u 10001 app
COPY faultlab-tasqueue /usr/local/bin/faultlab-tasqueue
USER 10001
EXPOSE 2112
ENTRYPOINT ["/usr/local/bin/faultlab-tasqueue"]
