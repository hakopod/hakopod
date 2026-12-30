Hakopod 0.1.0-alpha.103 reruns GitHub Actions jobs that a spot interruption stopped, shows what your runner VMs cost, and closes a gap in network isolation after a restart.

- **Lost jobs run again.** When the cloud takes a spot VM back, Hakopod finds the job that ran on it and reruns it on a new VM. This no longer needs a webhook. If a job cannot be rerun, you get an alarm that names the repository, the run and the reason. Pool status shows what became of each interruption.
- **Spending on runner VMs.** An application with runner pools on cloud VMs has a new Spending tab. It shows the estimated compute cost by hour, day or week for a period you choose, with spot and on-demand apart, and by pool, VM type and repository.
- **Network isolation after a restart.** Security fix; earlier releases are affected. After a reboot or a restart, K3s could take more than 5 minutes to apply the network rules that keep applications, databases and runner jobs apart. A setting now shortens this to about half a minute, and a runner pod starts its job only once its rules are in force.

**After the upgrade:**

- Give the GitHub credential of pools on spot VMs the permission **Actions: read and write**. Without it GitHub refuses the rerun, and you get the alarm instead.
- For AWS on-demand prices, allow `pricing:GetProducts` for the capacity's role. This is optional.
- New runner pods are protected as soon as the upgrade is done. The K3s setting takes effect the next time K3s starts, which the upgrade does not force.
- If you upgrade from the dashboard, or have worker or runner nodes besides the server, add the K3s setting there yourself. "Network rules after a restart" in docs/cockpit.md has the command.

**Good to know:**

- Spending is counted from this upgrade on. It is an estimate of compute time, without disks, traffic, taxes or discounts, and has not been compared with a real cloud bill. Prices of Google Cloud VMs are not known yet and are shown that way.
- A rerun repeats the lost job and the jobs that GitHub cancelled because of it. If a repeated deploy could do harm, put it on a pool with `spot_retries = 0`. See docs/managed-actions.md.
- An ordinary service can still reach blocked addresses for up to about a second after each start, because K3s adds its rules only then. If the server's own node address is public, pods with internet access can also connect to its Kubernetes API and kubelet ports, which still require credentials. See docs/threat-model.md.
- We tested the reruns against a simulated GitHub, and prices against simulated clouds plus Azure's public price list. We have not yet seen a real interruption followed by a rerun, nor this alarm in a live email or Slack account.

This release has two database migrations, which the upgrade runs for you. Hakopod Cloud does not have these changes yet. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.103/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.103
```

Upgrade an alpha.101 or alpha.102 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.103/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.103
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
