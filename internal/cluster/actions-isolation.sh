# K3s adds a pod's network rules shortly after the pod starts, and minutes later
# if K3s itself has just restarted. No job may run before that. The rules always
# block the Kubernetes API and the DNS service's metrics port, so wait until
# both stay closed. Two targets, because one of them can be down by itself.
dns=$(awk '$1=="nameserver" {print $2; exit}' /etc/resolv.conf)
: "${KUBERNETES_SERVICE_HOST:?}" "${KUBERNETES_SERVICE_PORT:?}" "${dns:?}"
closed=0 told=
while [ "$closed" -lt 2 ]; do
  nc -z -w 1 "$KUBERNETES_SERVICE_HOST" "$KUBERNETES_SERVICE_PORT" 2>/dev/null & api=$!
  nc -z -w 1 "$dns" 9153 2>/dev/null & metrics=$!
  open=
  wait "$api" && open=1
  wait "$metrics" && open=1
  if [ -z "$open" ]; then
    closed=$((closed + 1))
    continue
  fi
  [ -n "$told" ] || echo "Waiting for the network rules that isolate this runner."
  closed=0 told=1
  sleep 1
done
