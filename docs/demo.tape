# The README demo. Recorded with https://github.com/charmbracelet/vhs against a
# throwaway cluster, in an image that adds kubectl and a linux kubectl-fieldlord
# to ghcr.io/charmbracelet/vhs:
#   docker run --rm -v "$PWD":/vhs -v <kubeconfig>:/root/.kube/config:ro <image> demo.tape
# The hidden setup applies a Deployment as "helm", then changes it by hand with
# kubectl scale and kubectl set resources: the usual ownership mix-up.
# NO_COLOR keeps the tables aligned (colour codes currently shift tabwriter columns).
Output demo.gif
Set Shell "bash"
Set FontSize 14
Set Width 1560
Set Height 600
Set Theme "GitHub Dark"
Set TypingSpeed 35ms
Set Padding 20
Hide
Type `export PS1='$ ' NO_COLOR=1 && mkdir -p /tmp/demo && cd /tmp/demo` Enter
Type `printf '%s\n' 'apiVersion: apps/v1' 'kind: Deployment' 'metadata: {name: api, namespace: default}' 'spec:' '  replicas: 3' '  selector: {matchLabels: {app: api}}' '  template:' '    metadata: {labels: {app: api}}' '    spec:' '      containers:' '      - {name: api, image: "nginx:1.27", resources: {limits: {memory: 256Mi}}}' > api.yaml` Enter
Type `sed 's/replicas: 3/replicas: 2/; s/256Mi/384Mi/' api.yaml > desired.yaml && kubectl apply --server-side --field-manager=helm -f api.yaml >/dev/null` Enter
Type `kubectl scale deploy/api --replicas=5 >/dev/null && kubectl set resources deploy/api -c api --limits=memory=512Mi >/dev/null && kubectl rollout status deploy/api --timeout=120s >/dev/null && clear && echo SETUP-DONE` Enter
Wait+Screen@180s /SETUP-DONE/
Type "clear" Enter
Sleep 500ms
Show
Type "kubectl fieldlord explain deploy/api" Sleep 400ms Enter
Wait+Screen@60s /status.updatedReplicas/
Sleep 7s
Type "clear" Enter
Type "kubectl fieldlord drift deploy/api --expect-manager helm" Sleep 400ms Enter
Wait+Screen@60s /ATTRIBUTED/
Sleep 3s
Type "kubectl fieldlord predict deploy/api -f desired.yaml --as-manager helm" Sleep 400ms Enter
Wait+Screen@60s /would-clobber/
Sleep 7s
