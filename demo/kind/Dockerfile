ARG BASE=kindest/node:v1.36.4
FROM ${BASE}
COPY kubelet kubectl /usr/bin/
COPY kubeadm /usr/bin/kubeadm.real
COPY kubeadm-wrapper /usr/bin/kubeadm
COPY containerd containerd-shim-sandboxed-runc-v2 containerd-sandbox-init /usr/local/bin/
COPY version /kind/version
RUN chmod +x /usr/bin/kubeadm
