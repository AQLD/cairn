# Company trial on Kubernetes

What a platform team does for its employees, end to end, through the Helm
chart and a policy file: install, keys for five employees, workspaces within
the policy, flags past it refused, isolation, pause and wake, an engine pod
restart, a policy change by `helm upgrade`, and the audit. Results:
[docs/benchmarks.md](../../docs/benchmarks.md).

It runs on a k3s server node and touches only the namespace `cairn-trial`,
which it removes at the end.

1. Build the engine image and load it into the node's containerd, as
   `values.yaml` expects (`cairnd:trial`, never pulled):
   `docker build -f deploy/docker/Dockerfile -t cairnd:trial . && docker save cairnd:trial | ssh NODE sudo k3s ctr images import -`
2. Put in one folder on the node: the `cairn` CLI (linux), the chart
   (`deploy/helm/cairn` as `chart/`), and this folder's `agents.yaml`
   (the README quickstart's policy), `agents-v2.yaml` (the same, plus bob)
   and `values.yaml`.
3. `bash trial.sh FOLDER NODE_NAME` (the node the engine is pinned to).
