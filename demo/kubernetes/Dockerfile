# Build from repository root with bin/sandboxnet-node.
FROM alpine:3.23
RUN apk add --no-cache iproute2
COPY bin/sandboxnet-node /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/sandboxnet-node"]
