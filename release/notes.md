Hakopod 0.1.0-alpha.104 closes the two gaps in network isolation that alpha.103 left open. Security fix; earlier releases are affected.

- **Isolated from the first moment.** K3s adds the network rules of a pod only after it starts, so an application could reach blocked addresses for up to about a second. Services, jobs and invocations now start only once their rules are in force. Runner pods already waited; their check now also withstands a reload of the cluster DNS.
- **Control ports of public servers are closed.** If a server has a public address, applications with internet access could connect to its Kubernetes API, kubelet, etcd and Flannel ports. The first three still required credentials. These ports are now blocked on every address of your servers that Hakopod knows.

**After the upgrade:**

- Deploy each application once more, so that its pods start with the wait. The control ports are closed for running applications within a minute, without a deployment.
- Each node downloads a small `busybox` image from Docker Hub once. If a node cannot reach Docker Hub, set up a mirror first. See "Helper image" in docs/cockpit.md.
- If you have not yet set the K3s report interval from alpha.103 on every machine, do that too. See "Network rules after a restart" in docs/cockpit.md.

**Good to know:**

- Every start takes about 2 to 3 seconds longer, including cold starts of services that scale to zero. If you gave pods access to the Kubernetes API with a policy of your own, it is about 20 seconds.
- Sandbox sessions with `egress_proxy` can still reach blocked addresses for about their first second. Pods that run databases and platform helpers do not wait either.
- A worker's public address is covered only if Kubernetes lists it. Set `node-external-ip` on such a worker. See docs/threat-model.md.
- Kubernetes patches cannot change the new `wait-for-isolation` container.

This release has no database migrations. Hakopod Cloud does not have these changes yet. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.104/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.104
```

Upgrade an alpha.102 or alpha.103 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.104/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.104
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
