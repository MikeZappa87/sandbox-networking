ARG BASE=kindest/node:v1.36.4
FROM ${BASE} AS tools
RUN set -eu; mkdir -p /export/run/netns /export/tmp; \
    cp --parents /usr/sbin/ip $(ldd /usr/sbin/ip | awk '/=> \/|^[[:space:]]*\// { if ($2=="=>") print $3; else print $1 }') /export/
FROM scratch
COPY --from=tools /export/ /
COPY bin/sandboxnet-node /usr/local/bin/
ENV PATH=/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ENTRYPOINT ["/usr/local/bin/sandboxnet-node"]
