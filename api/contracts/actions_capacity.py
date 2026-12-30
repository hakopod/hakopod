"""Actions capacity: cloud accounts where GitHub pools run each job on a single-use VM."""
schemas["Actions"]["properties"]["capacity"] = {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "GitHub pools only. Runs each job on a single-use VM in this installation Actions capacity instead of a runner pod. The capacity decides the machine, so size, resources, architecture, node_name, workspace_size_gib and cache are refused. The pool's project and environment must be allowed to use it."}
schemas["Actions"]["properties"]["spot_retries"] = {"type": "integer", "minimum": 0, "maximum": 5, "description": "Requires capacity. Reruns of a workflow run after spot interruptions, per run. Defaults to 2; 0 turns automatic reruns off, and a lost job then raises an alarm. A rerun repeats the lost job, or every failed and cancelled job of the run, but never one of a pool with 0."}
schemas["ActionsSlot"]["properties"].update({
    "instance_id": {**S, "description": "VM slots: the cloud instance running this slot's job."},
    "instance_type": S,
    "instance_lifecycle": {"type": "string", "enum": ["spot", "on-demand"]},
    "instance_source": {"type": "string", "enum": ["cold", "standby"], "description": "VM slots: launched for this job, or a stopped standby of the capacity's warm pool started for it."},
})
schemas["ActionsEviction"] = obj({
    "slot_id": S, "capacity": S, "instance_id": S, "instance_type": S, "evicted_at": T,
    "repository": S, "run_id": I, "run_attempt": I,
    "rerun_state": {"type": "string", "enum": ["searching", "waiting", "rerun", "already_rerun", "no_job", "finished", "cancelled", "superseded", "failed", "unchecked"], "description": "searching: looking for the job the VM ran. waiting: the run must end before GitHub accepts a rerun. rerun: Hakopod started a rerun with it; with rerun_error, cancelled jobs of the run still need one and an alarm is raised. already_rerun: somebody else reran the run. no_job: the runner was idle. finished: the job ended before the VM did. cancelled: a person cancelled the run. superseded: a newer run of the same workflow exists for the pull request. failed: not rerun, see rerun_error; an alarm is raised. unchecked: Hakopod could not tell, or the interruption is older than this field."},
    "rerun_at": {**T, "description": "When Hakopod asked GitHub for the rerun, or gave up."},
    "rerun_error": {**S, "description": "Why the job was not rerun, or what the run still needs, and what to do about it."},
}, ["slot_id", "capacity", "instance_id", "instance_type", "evicted_at", "rerun_state"])
schemas["ActionsEviction"]["description"] = "A spot interruption of one of the pool's VMs, kept for 30 days."
pool_items = paths["/applications/{id}/actions"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]["properties"]["items"]["items"]
pool_items["properties"]["evictions"] = array(ref("ActionsEviction"))
pool_items["required"].append("evictions")
pools_answer = paths["/applications/{id}/actions"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]
pools_answer["properties"]["vm_usage"] = {**B, "description": "The application runs or ran pool jobs on cloud VMs, so it has spending to show."}
pools_answer["required"] = [*pools_answer.get("required", []), "vm_usage"]

SPENDING_COUNT = {"type": "integer", "minimum": 0}
SPENDING_GROUP = {
    "amounts": {**array(ref("ActionsSpendingAmount")), "description": "One entry per currency; currencies are never added together. Empty when no price is known, which is not zero."},
    "vm_seconds": {**SPENDING_COUNT, "description": "Time the VMs ran, unpriced ones included."},
    "vms": SPENDING_COUNT,
    "interrupted_vms": {**SPENDING_COUNT, "description": "VMs the cloud took back in this period."},
    "unpriced_vms": {**SPENDING_COUNT, "description": "VMs without a known price. They are missing from amounts."},
    "unpriced_spot_vms": {**SPENDING_COUNT, "description": "The spot VMs among unpriced_vms; the others are on-demand."},
    "unpriced_seconds": SPENDING_COUNT,
}
schemas["ActionsSpendingAmount"] = obj({
    "currency": {**S, "description": "ISO 4217 code, as the cloud lists its price."},
    "amount_micros": {**SPENDING_COUNT, "description": "Estimated compute cost in millionths of the currency unit."},
    "spot_micros": SPENDING_COUNT, "on_demand_micros": SPENDING_COUNT,
    "saved_micros": {**I, "description": "What spot VMs would have cost more at the on-demand price, for the saved_vms whose on-demand price is known."},
    "saved_vms": SPENDING_COUNT,
}, ["currency", "amount_micros", "spot_micros", "on_demand_micros", "saved_micros", "saved_vms"])
schemas["ActionsSpendingBucket"] = obj({"start": T, "end": T, **SPENDING_GROUP}, ["start", "end", *SPENDING_GROUP])
schemas["ActionsSpendingRow"] = obj({"name": {**S, "description": "Pool, instance type or repository. Empty when the repository is not known."}, **SPENDING_GROUP}, ["name", *SPENDING_GROUP])
schemas["ActionsSpending"] = obj({
    "from": T, "to": T, "time_zone": S, "group": {"type": "string", "enum": ["hour", "day", "week"]},
    "counting_since": {**T, "description": "When this installation began to record VM usage, or the start of its 400-day retention. Earlier spending is unknown."},
    "services": {**array(S), "description": "Pools of the application that run or ran jobs on VMs, for the service filter."},
    "has_usage": {**B, "description": "Whether any VM of the application is on record, inside the range or not."},
    "totals": obj(SPENDING_GROUP, [*SPENDING_GROUP]),
    "buckets": {**array(ref("ActionsSpendingBucket")), "description": "Consecutive hours, days or weeks. The first and last can be partial; a VM that ran across an edge is split there."},
    "by_service": array(ref("ActionsSpendingRow")), "by_instance_type": array(ref("ActionsSpendingRow")), "by_repository": array(ref("ActionsSpendingRow")),
    "unpriced": {**array(obj({"cloud": S, "lifecycle": S, "reason": {"type": "string", "enum": ["pending", "denied", "unlisted", "failed", "no_capacity", "expired", "unsupported"], "description": "pending: not read yet. denied: the capacity may not read it. unlisted: the cloud lists no single price. failed: the last try failed. no_capacity: no capacity of that cloud and region is left to read it. These are tried again. expired: the price of that time can no longer be read. unsupported: Hakopod reads no prices of this cloud."}, "vms": SPENDING_COUNT, "vm_seconds": SPENDING_COUNT}, ["cloud", "lifecycle", "reason", "vms", "vm_seconds"])), "description": "What unpriced_vms consists of."},
    "truncated": {**B, "description": "A breakdown lists only its 50 largest rows. Totals include the rest."},
}, ["from", "to", "time_zone", "group", "counting_since", "services", "has_usage", "totals", "buckets", "by_service", "by_instance_type", "by_repository", "unpriced", "truncated"])
schemas["ActionsSpending"]["description"] = "Estimated compute cost of the VMs that ran an application's GitHub Actions jobs, from public list prices. Disks, public IPv4 addresses, data transfer, waiting standbys, image builds, tax, discounts and credits are left out. The cloud bill is the authority."
route("/applications/{id}/actions/spending", "get", "getApplicationActionsSpending", ref("ActionsSpending"))
spending = paths["/applications/{id}/actions/spending"]["get"]
spending["parameters"] += [
    {"name": "from", "in": "query", "schema": T, "description": "Start of the range. Defaults to 30 calendar days in time_zone, today included. At most 400 days before to."},
    {"name": "to", "in": "query", "schema": T, "description": "End of the range, not included. Defaults to now."},
    {"name": "time_zone", "in": "query", "schema": {"type": "string", "maxLength": 64, "default": "UTC"}, "description": "IANA name, for example Europe/Berlin. Days begin at midnight there."},
    {"name": "group", "in": "query", "schema": {"type": "string", "enum": ["hour", "day", "week"], "default": "day"}, "description": "hour is allowed for at most two days. Weeks begin on Monday."},
    {"name": "service", "in": "query", "schema": {"type": "string", "maxLength": 63}, "description": "Only this pool."},
]
spending["summary"] = "Read an application's estimated Actions VM cost"
spending["description"] = "Adds up the machine time of its VM runner pools by hour, day or week. Requires deployments:read on the application."

ID_LIST = lambda pattern, most: {"type": "array", "items": {"type": "string", "pattern": pattern}, "minItems": 1, "maxItems": most, "uniqueItems": True}
schemas["ActionsCapacity"] = obj({
    "name": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"},
    "cloud": {"type": "string", "enum": ["aws", "gcp", "azure"], "description": "aws runs jobs on EC2; gcp on Compute Engine; azure on Azure virtual machines."},
    "region": {**S, "description": "AWS region, for example eu-central-1, Google Cloud region, for example us-central1, or Azure location, for example eastus."},
    "role_arn": {**S, "description": "AWS only, required there. IAM role Hakopod assumes from its own AWS credential chain."},
    "external_id": {**S, "description": "AWS only. External ID for the role's trust policy. Omit to use the installation's generated one."},
    "project": {"type": "string", "pattern": "^[a-z][a-z0-9-]{4,28}[a-z0-9]$", "description": "Google Cloud only, required there. The project runners are launched in."},
    "zones": {**ID_LIST("^([a-z]([-a-z0-9]{0,61}[a-z0-9])?|[1-9])$", 10), "description": "Google Cloud: required, zones of the region to try, in order. Azure: optional, up to 3 availability zones such as \"1\"; omit to launch without a zone."},
    "subscription_id": {"type": "string", "pattern": "^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$", "description": "Azure only, required there. The subscription runners are launched in."},
    "resource_group": {"type": "string", "pattern": "^[-\\w._()]{0,89}[-\\w_()]$", "description": "Azure only, required there. The resource group runners are launched in; grant Hakopod's own Azure identity the documented role on it. Runner VMs get no identity."},
    "service_account": {**S, "description": "Google Cloud only, required there. Service account Hakopod impersonates from its own Google identity; grant that identity Service Account Token Creator on it. Runner VMs get no service account."},
    "subnet_ids": {**ID_LIST("^(subnet-[0-9a-f]{8,17}|[a-z]([-a-z0-9]{0,61}[a-z0-9])?|/subscriptions/[0-9a-fA-F-]{36}/resourceGroups/[-\\w._()]{1,90}/providers/Microsoft\\.Network/virtualNetworks/[-\\w.]{2,64}/subnets/[-\\w.]{1,80})$", 10), "description": "AWS: subnets with outbound access to GitHub. Google Cloud: one subnetwork name in the region. Azure: one subnet resource ID in the region. Nothing inbound is needed."},
    "security_group_ids": {**ID_LIST("^sg-[0-9a-f]{8,17}$", 5), "description": "AWS only, required there. Security groups for the runners. They need no inbound rules."},
    "instance_types": {**ID_LIST("^([a-z][a-z0-9-]{0,15}\\.[a-z0-9]{1,16}|[a-z][a-z0-9]{1,5}-[a-z0-9-]{1,40}|Standard_[A-Za-z0-9_]{1,40})$", 20), "description": "EC2 instance types, Compute Engine machine types or Azure VM sizes, tried in order (on Google Cloud and Azure, each in every zone)."},
    "architecture": {"type": "string", "enum": ["amd64", "arm64"]},
    "spot": {**B, "description": "Launch on spot capacity; false launches on-demand only."},
    "disk_gib": {"type": "integer", "minimum": 20, "maximum": 2000, "description": "Root volume size. Defaults to 100."},
    "max_instances": {"type": "integer", "minimum": 1, "maximum": 1000, "description": "Hard ceiling on instances across every pool using this capacity."},
    "environments": {"type": "array", "items": S, "minItems": 1, "maxItems": 100, "description": "project/environment pairs allowed to use this capacity, or \"*\" for every environment."},
    "image": {"type": "string", "pattern": "^(runs-on-full|hakopod-minimal|ami-[0-9a-f]{8,17}|resolve:ssm:/[A-Za-z0-9_./-]{1,200}|projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/global/images/(family/)?[a-z]([-a-z0-9]{0,61}[a-z0-9])?|ubuntu-24\\.04|[A-Za-z0-9][-A-Za-z0-9_.]{0,63}(:[-A-Za-z0-9_.]{1,64}){3}|/subscriptions/[-\\w.()/]{1,400})$", "description": "runs-on-full (AWS default): RunsOn's public GitHub-compatible Ubuntu 24.04 image, newest at launch; needs disk_gib of at least 30. hakopod-minimal (Google Cloud default): an image Hakopod builds in this account with build-image. ubuntu-24.04 (Azure default): Canonical's marketplace image, with Docker and the runner installed at boot. Or your own Ubuntu image: an AMI ID or resolve:ssm: parameter on AWS, a projects/PROJECT/global/images/[family/]NAME path on Google Cloud, a publisher:offer:sku:version URN or an image resource ID on Azure. Azure does not take runs-on-full or hakopod-minimal yet."},
    "warm_pool": {"type": "integer", "minimum": 0, "maximum": 50, "description": "Stopped on-demand standbys kept ready to start for a job; they count toward max_instances. Defaults to 0. Must be 0 on Azure for now."},
}, ["name", "cloud", "region", "subnet_ids", "instance_types", "architecture", "spot", "max_instances", "environments"])
schemas["ActionsCapacityImage"] = obj({
    "capacity": S, "state": {"type": "string", "enum": ["building", "available", "failed"]},
    "builder_id": {**S, "description": "The instance installing the image while it builds."},
    "building_image_id": {**S, "description": "The image being created; launches keep image_id until it is available."},
    "image_id": {**S, "description": "The image launches use."},
    "message": S, "requested_at": T, "updated_at": T,
}, ["capacity", "state", "requested_at", "updated_at"])
schemas["ActionsCapacityImage"]["description"] = "A capacity's hakopod-minimal image build."
schemas["ActionsCapacitySettings"] = obj({"external_id": {**S, "description": "Generated once per installation. Put it in each role's trust policy as sts:ExternalId."}, "installation_id": {**S, "description": "Value of the hakopod-installation tag on every instance; condition the role's TerminateInstances on it."}, "capacities": array(ref("ActionsCapacity")), "revision": I, "images": {**mapping(ref("ActionsCapacityImage")), "description": "hakopod-minimal image builds, keyed by capacity."}}, ["external_id", "installation_id", "capacities", "revision", "images"])
schemas["ActionsCapacityInput"] = obj({"capacities": {"type": "array", "items": ref("ActionsCapacity"), "maxItems": 20}, "expected_revision": I}, ["capacities", "expected_revision"])
schemas["ActionsCapacityTestInput"] = obj({"launch": {**B, "description": "Also launch the smallest on-demand instance of the capacity's architecture and terminate it."}})
schemas["ActionsCapacityTest"] = obj({"capacity": S, "external_id": S, "warnings": array(S), "instance_id": S, "instance_type": S}, ["capacity", "external_id", "warnings"])
route("/settings/actions-capacity", "get", "getActionsCapacity", ref("ActionsCapacitySettings"))
route("/settings/actions-capacity", "put", "putActionsCapacity", ref("ActionsCapacitySettings"), ref("ActionsCapacityInput"))
route("/settings/actions-capacity/{name}/test", "post", "testActionsCapacity", ref("ActionsCapacityTest"), ref("ActionsCapacityTestInput"))
route("/settings/actions-capacity/{name}/build-image", "post", "buildActionsCapacityImage", ref("ActionsCapacityImage"), status="202")
for path, method, text, description in [
    ("/settings/actions-capacity", "get", "Get the Actions capacity", "Installation administrators only. The first read generates the installation's external ID."),
    ("/settings/actions-capacity", "put", "Replace the Actions capacity", "Installation administrators only. Optimistic revision; a capacity still used by a pool cannot be removed. Every change is audited."),
    ("/settings/actions-capacity/{name}/build-image", "post", "Build a hakopod-minimal image", "Installation administrators only. The capacity's image must be hakopod-minimal. The Actions worker launches a stock Ubuntu builder in the capacity's account, installs Docker and the pinned runner, images it and removes older images; launches use the previous image until the new one is available. Audited."),
    ("/settings/actions-capacity/{name}/test", "post", "Test an Actions capacity", "Installation administrators only. Assumes the role and reads the subnets and security groups on AWS; impersonates the service account, reads the subnetwork and reports firewall rules open to the internet on Google Cloud; reads the resource group, the subnet's region and network security group rules open to the internet on Azure. With launch, starts and terminates one small on-demand instance."),
]:
    paths[path][method]["summary"] = text
    paths[path][method]["description"] = description
