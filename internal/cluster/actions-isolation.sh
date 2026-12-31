# K3s adds a pod's network rules shortly after the pod starts, and later still if
# K3s itself has just restarted. Nothing of a user may run before that. The rules always
# allow the DNS service's port 53 and never its metrics port 9153. So they are in
# force once 53 answers and 9153 does not; 53 shows that the service is there.
# K3s's CoreDNS closes 9153 for a moment when it reloads, hence two rounds with a
# pause between them. A blocked port never answers, so do not wait a full second.
dns=${1:-$(awk '$1=="nameserver" {print $2; exit}' /etc/resolv.conf)}
: "${dns:?}"
trap 'exit 143' TERM
isolated=0 told=
while [ "$isolated" -lt 2 ]; do
  timeout 0.4 nc -z -w 1 "$dns" 9153 2>/dev/null & metrics=$!
  timeout 0.4 nc -z -w 1 "$dns" 53 2>/dev/null & answers=$!
  round=1
  if wait "$metrics" 2>/dev/null; then round=; fi
  wait "$answers" 2>/dev/null || round=
  if [ -n "$round" ]; then
    isolated=$((isolated + 1))
    [ "$isolated" -ge 2 ] || sleep 0.3
    continue
  fi
  [ -n "$told" ] || echo "Waiting for cluster DNS and the network rules that isolate this pod."
  isolated=0 told=1
  sleep 0.2
done
