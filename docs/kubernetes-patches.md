# Kubernetes patches

Hakopod turns each long-running service into a Deployment, a ClusterIP
Service (when the service has a port) and an Ingress (when it is public). Most
needs are covered by TOML fields. When one is not, such as a toleration for a
dedicated node pool, an extra probe or an annotation a mesh or HAProxy reads, a
service can carry a YAML patch for any of those three objects.

Patches are strategic-merge patches, the same format as `kubectl patch`. Hakopod
builds the object exactly as it would without a patch, applies the patch, and
compares the result with what it built. If the patch changes a protected field
the release fails before anything is applied, and the error names the field.

## Turning it on

Patches are off for every installation until an administrator enables them in
**Settings → Kubernetes patches**, or with the API:

```sh
curl -X PUT "$HAKOPOD_URL/api/v1/settings/kubernetes-patches" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"enabled": true, "expected_revision": 0}'
```

`expected_revision` is `0` the first time and the `revision` you read after that;
a stale revision returns 409. Every change is recorded in the audit log.

With the setting on, a release that **adds or changes** a patch also needs the
`kubernetes:patch` permission. Installation administrators and project admins
have it; the built-in developer and viewer roles do not. A custom role or API key
can be granted it. A CLI session asks for it with
`hakopod login --project P --environment E --allow-kubernetes-patch`; like
`pods:exec`, a CLI or machine key must name the grant, and an `admin` wildcard
on the key is not enough. Deployments started from a Git source run with that
source's deploy grant, which does not include `kubernetes:patch`, so a Git push
cannot add or change a patch.

Patches show in the plan diff as the service field `kubernetes` and are kept in
deployment history like every other field. Do not put secrets in them; use a
secret reference in the specification.

Turning the setting off blocks new and changed patches only. A service keeps
the patches it already has, and redeploying, restarting or rolling it back to a
revision with the same patches still works. Removing a patch never needs the
setting or the permission.

## Example

```toml
[services.api]
image = "ghcr.io/acme/api:1.4"
port = 8080
public = true

[services.api.kubernetes]
deployment = '''
spec:
  template:
    metadata:
      annotations:
        prometheus.io/scrape: "true"
    spec:
      tolerations:
        - key: dedicated
          operator: Equal
          value: api
          effect: NoSchedule
      containers:
        - name: app
          livenessProbe:
            httpGet:
              path: /livez
              port: 8080
            periodSeconds: 10
'''
ingress = '''
metadata:
  annotations:
    haproxy.org/load-balance: leastconn
    haproxy.org/timeout-server: 120s
'''
```

The service container is always named `app`; use that name when patching it.

Each patch is a YAML mapping of at most 16 KiB. It cannot set `apiVersion`,
`kind`, `metadata.name` or `metadata.namespace`. A misspelt field is refused
instead of silently ignored. The `service` patch needs a service with a port and
the `ingress` patch needs a public service with a port. Jobs, scheduled jobs,
sandbox sessions, Actions pools and serverless services do not accept patches.

## What a patch may change

**Deployment.** New labels and annotations on the Deployment and its pod
template. In the pod: `tolerations` (added), `nodeSelector` (keys added),
`affinity` (only when Hakopod set none, which it does for `node_name` and some
shared volumes), `topologySpreadConstraints`, `priorityClassName`,
`terminationGracePeriodSeconds`, `dnsPolicy`, `dnsConfig`, `hostAliases`,
`enableServiceLinks`, `readinessGates` and new `emptyDir` or `downwardAPI`
volumes. In each existing container: `env`, `resources` (cpu, memory and
ephemeral-storage), `livenessProbe`, `readinessProbe`, `startupProbe`,
`lifecycle`, `ports` without `hostPort` or `hostIP`, `volumeMounts` for volumes the patch adds, and
`terminationMessagePath`/`terminationMessagePolicy`.

**Service.** New labels and annotations, extra ports, `sessionAffinity`,
`sessionAffinityConfig`, `publishNotReadyAddresses`, `internalTrafficPolicy` and
`trafficDistribution`. HAProxy annotations follow the rules below.

**Ingress.** Annotations under `haproxy.org/` only, added or overriding the ones
Hakopod sets (such as `haproxy.org/timeout-server`).

**HAProxy annotations.** The ingress controller reads its annotations from the
Service as well as from the Ingress, and the Service wins, so both objects have
the same rules. On a Service the controller also takes the prefix `haproxy.com/`
and names without any prefix, such as `load-balance`; the rules cover those too.
A patch may set the names below, and no others.

All applications share one HAProxy configuration, and HAProxy refuses it as a
whole when one value is wrong. Each annotation therefore has a type, and a value
HAProxy would refuse fails the release with an error that names the annotation
and the part that is wrong. An empty value means unset, except where noted.

| Annotation | Value |
| --- | --- |
| `abortonclose`, `check`, `cors-enable`, `forwarded-for`, `server-ssl`, `ssl-redirect` | `true` or `false` (also `on`, `off`, `enabled`, `disabled`) |
| `cors-allow-credentials`, `cors-respond-to-options` | `true` or `false` |
| `timeout-check`, `timeout-server` | A time such as `500ms`, `30s`, `5m`, `1h` or `2d`, at most about 24 days |
| `check-interval`, `rate-limit-period` | The same, above zero. An empty `rate-limit-period` is refused |
| `cors-max-age` | The same, or `-1s` |
| `pod-maxconn`, `rate-limit-requests` | A number from 0 to 2147483647 |
| `scale-server-slots` | 1 to 1000 |
| `rate-limit-size` | `100k` to `1m` |
| `rate-limit-status-code` | 200, 400, 401, 403, 404, 405, 407, 408, 410, 413, 421, 422, 425, 429 or 500 to 504 |
| `allow-list`, `whitelist`, `deny-list`, `blacklist` | IP addresses and CIDR ranges, separated by commas |
| `rate-limit-whitelist` | The same, at most 40 |
| `load-balance` | `roundrobin`, `static-rr`, `leastconn`, `first`, `source`, `random`, `rdp-cookie`, `hdr(name)`, `uri` or `url_param name`, with their usual options |
| `check-http` | A path, or a method, a path and optionally `HTTP/1.0` or `HTTP/1.1` |
| `cookie-persistence`, `cookie-persistence-no-dynamic` | A cookie name; set only one of the two |
| `send-proxy-protocol` | `proxy`, `proxy-v1`, `proxy-v2`, `proxy-v2-ssl` or `proxy-v2-ssl-cn` |
| `server-proto` | `h1` or `h2` |
| `cors-allow-headers` | Header names separated by commas, or `*` |
| `cors-allow-methods` | HTTP methods separated by commas, or `*` |
| `cors-allow-origin` | `*` or a simple regular expression, such as `^https://[a-z0-9-]+\.example\.com$` |
| `request-set-header`, `response-set-header` | One header per line: a name, a space and the text |
| `request-capture` | One expression per line |
| `request-capture-len` | 1 to 8192. Empty is refused |
| `request-redirect` | A host, optionally with `http://` or `https://` before it and a path after it |
| `request-redirect-code`, `ssl-redirect-code` | 301, 302, 303, 307 or 308. Empty is refused |
| `ssl-redirect-port` | 1 to 65535. Empty is refused |

Names the controller reads only from its own ConfigMap, such as `timeout-client`,
are accepted but have no effect. The annotations for access lists, `cors-*`,
`rate-limit-*`, `request-*`, `response-set-header` and `ssl-redirect*` work only on
an Ingress; the others work on both objects.

Some rules need more words:

- **Expressions.** Header texts and `request-redirect` may contain expressions
  such as `%[src]`, and `request-capture` takes them without the `%[ ]`. Write `%%`
  for a percent sign. An expression can only read the request, response or
  connection at hand:
  - anywhere: `capture.req.method`, `capture.req.uri`, `capture.req.ver`, `cookie`,
    `date`, `dst`, `dst_port`, `hdr`, `method`, `src`, `src_port`, `ssl_c_i_dn`,
    `ssl_c_s_dn`, `ssl_c_used`, `ssl_c_verify`, `ssl_fc`, `ssl_fc_cipher`,
    `ssl_fc_protocol`, `ssl_fc_sni`, `unique-id` and `uuid`;
  - not in `response-set-header`: `base`, `cook`, `path`, `pathq`, `query`,
    `req.cook`, `req.fhdr`, `req.hdr`, `req.ver`, `url`, `url_param` and `urlp`;
  - only in `response-set-header`: `res.cook`, `res.fhdr`, `res.hdr` and `status`;
  - followed by any of `base64`, `bytes`, `field`, `hex`, `http_date` (after
    `date`), `iif` (after `ssl_fc` or `ssl_c_used`), `ipmask` (after `src` or
    `dst`), `length`, `lower`, `upper`, `url_enc` and `word`.

  Variables, maps, files, the environment and everything else are refused.
- **Headers.** A text cannot contain `#`, `"`, `\` or `$`, but may be in double quotes as
  a whole. `request-set-header` cannot set `Host`, `CF-Connecting-IP`, `X-Real-IP`,
  `CF-IPCountry` or `CloudFront-Viewer-Country`, because Hakopod Edge reads them
  afterwards.
- **Length.** A header line, expression, origin, redirect, header list or check path
  is at most 1 KiB.
- **Address lists.** `patterns/` files are refused, because Hakopod installs none.
- **Rate limits.** `rate-limit-requests` also needs `rate-limit-period`. Applications
  that use the same period share one table of client addresses: a client's requests
  to one of them count towards the limit of the other, and the table has the size
  one of them asked for. Use a period of your own, such as `61s`, for a count of
  your own.
- **Origins.** The regular expression may use literals, `.`, classes, groups, `|`,
  anchors, repetition and the escapes `\d`, `\w`, `\s` and `\b`. HAProxy stops an
  expression that needs too many steps, but one with nested repetition such as
  `(a+)+$` can still cost the shared proxy noticeable time for each request to that
  service. Keep it simple.

## Protected fields

Everything not listed above stays exactly as Hakopod generated it, including
fields Kubernetes adds in future releases. In particular:

- **Every object:** `apiVersion`, `kind`, `status`, and all of `metadata` other
  than labels and annotations (name, namespace, owner references, finalizers).
  Labels and annotations Hakopod sets cannot be changed or removed, and new keys
  cannot contain `hakopod` or use a `kubernetes.io` or `k8s.io` prefix other
  than the recommended `app.kubernetes.io/` labels. This keeps ownership,
  network membership and AppArmor profiles out of reach.
- **Deployment spec:** `replicas`, `selector`, `strategy`, `minReadySeconds`,
  `revisionHistoryLimit`, `progressDeadlineSeconds` and `paused`. Use
  `replicas`, `autoscaling` and `update_strategy` in TOML.
- **Pod:** `serviceAccountName`, `automountServiceAccountToken`, `hostNetwork`,
  `hostPID`, `hostIPC`, `hostUsers`, `shareProcessNamespace`, `securityContext`,
  `nodeName`, `runtimeClassName`, `schedulerName`, `imagePullSecrets`,
  `resourceClaims`, `os`, `overhead`, `priority`, `preemptionPolicy`,
  `restartPolicy` and `ephemeralContainers`. A `priorityClassName` starting with
  `system-` is refused.
- **Scheduling:** Hakopod's own tolerations, node selector keys and affinity stay.
  An added toleration must name a taint key (an empty key tolerates every taint)
  and cannot tolerate a taint whose key contains `hakopod`.
- **Volumes:** Hakopod's volumes stay as generated. A patch may add only
  `emptyDir` and `downwardAPI` volumes: `secret`, `configMap` and `projected`
  volumes could read Hakopod's own credentials or a service account token in the
  namespace, and `hostPath` and every other source are refused.
- **Containers:** containers and init containers (including Hakopod's sidecars)
  cannot be added, removed or reordered. In each one `image` (the resolved
  digest), `imagePullPolicy`, `command`, `args`, `workingDir`, `securityContext`
  (privileged, runAsNonRoot, runAsUser/runAsGroup, allowPrivilegeEscalation,
  capabilities, seccompProfile, readOnlyRootFilesystem), `envFrom` and
  `volumeDevices` stay. Environment variables Hakopod reads from a secret or
  binding cannot change, and new ones cannot read a Secret or ConfigMap
  (`fieldRef` and `resourceFieldRef` are fine). Resource names other than cpu,
  memory and ephemeral-storage, such as GPUs, stay. Probes and lifecycle hooks
  cannot name a `host`, because the kubelet would connect from the node.
- **Service:** `type` stays `ClusterIP`; `selector`, `clusterIP`, `externalIPs`,
  `loadBalancerIP`, `externalName` and the other external-exposure fields stay.
  Hakopod's ports cannot be changed or removed. The HAProxy annotations refused on
  the Ingress are refused here too.
- **Ingress:** the whole spec (`ingressClassName`, hosts, paths, backends and
  TLS). Annotations outside `haproxy.org/`, such as `cert-manager.io/*`, are
  refused, and so are the HAProxy annotations that inject configuration, read a
  Secret or change what Hakopod Edge sees: any `*-snippet`, `cr-*`, `auth-type`,
  `auth-secret`, `auth-realm`, `server-ca`, `server-crt`, `client-ca`,
  `client-crt-optional`, `ssl-certificate`, `ssl-passthrough`, `src-ip-header`,
  `route-acl`, `path-rewrite`, `set-host`, `standalone-backend` and any name the
  installed controller does not document for a patch.

Annotations a patch adds are recorded on the object and removed by the next
release once the patch no longer sets them. They are applied again on every
release, so a hand edit in the cluster does not survive.

## Seeing the result

`hakopod manifests shop --service api` prints the Deployment, Service and
Ingress of the current revision as YAML with the patches applied, without
applying anything. Omit `--service` for every long-running service. The same
output is available from `GET /api/v1/applications/{id}/manifests?service=api`
with `deployments:read`. Secrets are separate objects and never appear. Bindings
resolved while deploying, namely environment snapshots, workload identity,
container daemon, runtime and node profiles, registry credentials and reserved
capacity, are not shown; a deployment applies the same patch and the same
checks on top of them.

A patch that touches a protected field is refused when the release is accepted,
again before the deployment applies anything, and by `hakopod manifests`.

## After an upgrade

An upgrade can bring stricter checks. This release gives every HAProxy annotation
a type. These values may have worked before and are refused now:

- an annotation that is not in the [table above](#what-a-patch-may-change), on the
  Ingress or on the Service;
- expressions other than those listed, and short forms such as `%ci` or `%HU` (use
  `%[src]` or `%[capture.req.uri]` and the like);
- `#`, `"`, `\` or `$` inside a header text, and words such as `env(`, `map(`,
  `set-var(` or `dump_all_vars` anywhere in a header or redirect: the controller
  drops the whole annotation, with all its other lines;
- a line break, also at the end, in any annotation other than `request-capture`,
  `request-set-header` and `response-set-header`. YAML's `|` adds one; write the
  value on the same line as the name. With a line break in an address list the
  controller refuses every visitor;
- quotes around the list in `cors-allow-headers`;
- `request-set-header` for `Host`, `X-Real-IP` or another header Hakopod Edge reads;
- `patterns/` files in address lists, and more than 40 addresses in
  `rate-limit-whitelist`;
- `rate-limit-requests` without `rate-limit-period`, or with one above 24 days. **Remove
  this one before you update HAProxy or restart the server**; see below;
- `cors-allow-credentials` and `cors-respond-to-options` with `on`, `1` or `enabled`, which
  had no effect, and both cookie annotations together, which set no cookie;
- a `rate-limit-size` below `100k` or above `1m`, and a `scale-server-slots` above
  1000;
- a `cors-allow-origin` that uses spaces, quotes, `#`, look-around or other
  constructs beyond a simple regular expression, or more than 50 groups;
- a `check-http` with more than a method, a path and a version;
- a header line, expression, origin, redirect, header list or check path longer
  than 1 KiB.

A service whose saved patch is refused keeps running as it is, and the old
annotation stays on the object in the cluster. Its next release, restart or
rollback fails with the name of the annotation. New custom hostnames of that
service wait; hostnames you remove are still taken out of the routing at once.
Change or remove the annotation in the patch and deploy.

**A rate limit without a valid period can stop all public traffic.** With such an annotation in
the cluster, HAProxy refuses the settings of every application. A running controller keeps
its last good settings, but a controller that starts again never becomes ready. This is also
so in earlier releases. `installer.sh --update ingress` and the public TCP module check for it
and refuse to continue. Check yourself before you restart a server:

```sh
sudo /opt/hakopod/tools/kubectl --kubeconfig=/etc/hakopod/admin-kubeconfig get ingress -A \
  -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,REQUESTS:.metadata.annotations.haproxy\.org/rate-limit-requests,PERIOD:.metadata.annotations.haproxy\.org/rate-limit-period'
```

Every row with a number under `REQUESTS` needs a time of up to 24 days under `PERIOD`. If it
does not have one, take the annotation out of the patch of the application, then remove it
from the cluster:

```sh
sudo /opt/hakopod/tools/kubectl --kubeconfig=/etc/hakopod/admin-kubeconfig \
  annotate ingress -n NAMESPACE NAME haproxy.org/rate-limit-requests-
```
