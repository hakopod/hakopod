# K3s adds a pod's network rules shortly after the pod starts, and later still if
# K3s itself has just restarted. Nothing of a user may run before that. The rules always
# allow the DNS service's port 53 and never its metrics port 9153. So they are in
# force once 53 answers and 9153 does not; 53 shows that the service is there.
# When CoreDNS reloads it closes 9153 while 53 still answers, normally for
# milliseconds but for up to 5 seconds when a client holds a connection open. The
# rules block the Kubernetes API as well, so two rounds with a pause between them are
# enough if that is closed in both. Where someone granted access to the API, 9153 must
# stay closed for longer than such a reload instead.
# A blocked port never answers, so do not wait a full second.
dns=${1:-$(awk '$1=="nameserver" {print $2; exit}' /etc/resolv.conf)}
: "${dns:?}"
kubernetes=${2:-${KUBERNETES_SERVICE_HOST:-}}
trap 'exit 143' TERM
isolated=0 closed=0 told=
while :; do
  timeout 0.4 nc -z -w 1 "$dns" 9153 2>/dev/null & metrics=$!
  timeout 0.4 nc -z -w 1 "$dns" 53 2>/dev/null & answers=$!
  timeout 0.4 nc -z -w 1 "${kubernetes:-127.0.0.1}" 443 2>/dev/null & api=$!
  round=1
  if wait "$metrics" 2>/dev/null; then round=; fi
  wait "$answers" 2>/dev/null || round=
  if wait "$api" 2>/dev/null || [ -z "$kubernetes" ]; then closed=0; else closed=$((closed + 1)); fi
  if [ -n "$round" ]; then
    isolated=$((isolated + 1))
    if [ "$isolated" -ge 30 ] || { [ "$isolated" -ge 2 ] && [ "$closed" -ge 2 ]; }; then break; fi
    sleep 0.3
    continue
  fi
  [ -n "$told" ] || echo "Waiting for cluster DNS and the network rules that isolate this pod."
  isolated=0 closed=0 told=1
  sleep 0.2
done
