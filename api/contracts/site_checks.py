"""Site checks: outside looks at an address, jobs that call in, and public status pages."""
CHECK_TIME = {"anyOf": [T, {"type": "null"}]}
CHECK_KIND = {"type": "string", "enum": ["http", "job"]}
CHECK_STATUS = {"type": "string", "enum": ["pending", "up", "down", "paused", "stale"], "description": "pending has no result yet; paused is switched off; stale has no recent result, so its last state is not trusted."}
CHECK_SHARE = {"anyOf": [{"type": "number"}, {"type": "null"}], "description": "http: share of the watched time that worked. job: share of expected calls that arrived. 0 to 100; null without results."}
def bounded(low, high, **extra): return {"type": "integer", "minimum": low, "maximum": high, **extra}
CHECK_FIELDS = {
    "name": {"type": "string", "minLength": 1, "maxLength": 80},
    "enabled": B,
    "url": {**S, "description": "http only. An http or https address without credentials or a fragment."},
    "expected_status": bounded(0, 599, description="http only. The exact status code that counts as working; 0 accepts any answer from 200 to 399. Redirects are not followed."),
    "interval_seconds": bounded(60, 3600, description="http only. Time between looks while the site works. A failing site is looked at every minute."),
    "failures_to_alarm": bounded(1, 10, description="http only. Failed looks in a row before the site counts as down."),
    "period_seconds": bounded(300, 2678400, description="job only. How often the job calls."),
    "grace_seconds": bounded(60, 86400, description="job only. How late a call may be."),
}
schemas["SiteCheck"] = obj({
    "id": S, "project": S, "environment": S, "kind": CHECK_KIND, **CHECK_FIELDS, "revision": I,
    "status": CHECK_STATUS, "consecutive_failures": I, "last_checked_at": CHECK_TIME, "last_ok_at": CHECK_TIME,
    "last_status_code": I, "last_latency_ms": I, "last_error": S, "certificate_expires_at": CHECK_TIME, "next_check_at": CHECK_TIME,
    "uptime_30d": CHECK_SHARE,
    "created_at": T, "updated_at": T, "can_manage": B,
}, ["id", "project", "environment", "kind", *CHECK_FIELDS, "revision", "status", "consecutive_failures", "last_checked_at", "last_ok_at", "last_status_code", "last_latency_ms", "last_error", "certificate_expires_at", "next_check_at", "uptime_30d", "created_at", "updated_at", "can_manage"])
schemas["SiteCheckList"] = obj({"items": array(ref("SiteCheck")), "can_manage": B, "limit": I}, ["items", "can_manage", "limit"])
schemas["SiteCheckDay"] = obj({"day": {"type": "string", "format": "date"}, "uptime": CHECK_SHARE, "successes": I, "failures": I, "average_latency_ms": I}, ["day", "uptime", "successes", "failures", "average_latency_ms"])
schemas["SiteCheckOutage"] = obj({"started_at": T, "ended_at": CHECK_TIME, "reason": S}, ["started_at", "ended_at", "reason"])
schemas["SiteCheckDetail"] = obj({
    "check": ref("SiteCheck"),
    "days": {**array(ref("SiteCheckDay")), "description": "Up to 90 days, oldest first. Days without a result are left out."},
    "outages": {**array(ref("SiteCheckOutage")), "description": "The newest 50 outages, newest first."},
}, ["check", "days", "outages"])
schemas["SiteCheckCreate"] = obj({"project": S, "environment": S, "kind": CHECK_KIND, **CHECK_FIELDS}, ["project", "environment", "kind", "name"])
schemas["SiteCheckCreated"] = obj({"check": ref("SiteCheck"), "check_in_url": {**S, "description": "job only, otherwise empty. The secret address the job calls. It is shown once."}}, ["check", "check_in_url"])
schemas["SiteCheckUpdate"] = obj({**CHECK_FIELDS, "expected_revision": I}, ["name", "enabled", "expected_revision"])
schemas["SiteCheckTestInput"] = obj({"project": S, "environment": S, "url": CHECK_FIELDS["url"], "expected_status": CHECK_FIELDS["expected_status"]}, ["project", "environment", "url"])
schemas["SiteCheckTestResult"] = obj({"ok": B, "status_code": I, "latency_ms": I, "error": S, "certificate_expires_at": CHECK_TIME}, ["ok", "status_code", "latency_ms", "error", "certificate_expires_at"])
schemas["StatusPageCheck"] = obj({"check_id": S, "label": {"type": "string", "minLength": 1, "maxLength": 80}}, ["check_id", "label"])
PAGE_FIELDS = {
    "slug": {"type": "string", "pattern": "^[a-z0-9](?:[a-z0-9-]{1,61}[a-z0-9])$", "description": "The last part of the public address. Unique in the installation."},
    "title": {"type": "string", "minLength": 1, "maxLength": 80}, "message": {"type": "string", "maxLength": 1000},
    "published": B, "checks": {**array(ref("StatusPageCheck")), "maxItems": 20},
}
schemas["StatusPage"] = obj({"id": S, "project": S, "environment": S, **PAGE_FIELDS, "url": S, "network_restricted": {**B, "description": "The installation only admits listed networks, so other visitors cannot open the page."}, "revision": I, "created_at": T, "updated_at": T, "can_manage": B}, ["id", "project", "environment", *PAGE_FIELDS, "url", "network_restricted", "revision", "created_at", "updated_at", "can_manage"])
schemas["StatusPageList"] = obj({"items": array(ref("StatusPage"))}, ["items"])
schemas["StatusPageCreate"] = obj({"project": S, "environment": S, **PAGE_FIELDS}, ["project", "environment", *PAGE_FIELDS])
schemas["StatusPageUpdate"] = obj({**PAGE_FIELDS, "expected_revision": I}, [*PAGE_FIELDS, "expected_revision"])
schemas["PublicStatusCheck"] = obj({
    "label": S, "kind": CHECK_KIND, "status": {"type": "string", "enum": ["up", "down", "unknown"]},
    "uptime_90d": {"anyOf": [{"type": "number"}, {"type": "null"}]},
    "days": array(obj({"day": {"type": "string", "format": "date"}, "uptime": {"type": "number"}}, ["day", "uptime"])),
    "outages": array(obj({"started_at": T, "ended_at": CHECK_TIME}, ["started_at", "ended_at"])),
}, ["label", "kind", "status", "uptime_90d", "days", "outages"])
schemas["PublicStatusPage"] = obj({"title": S, "message": S, "status": {"type": "string", "enum": ["up", "down", "unknown"]}, "generated_at": T, "checks": array(ref("PublicStatusCheck"))}, ["title", "message", "status", "generated_at", "checks"])

check_scope = [{"name": name, "in": "query", "required": True, "schema": S} for name in ["project", "environment"]]
route("/site-checks", "get", "listSiteChecks", ref("SiteCheckList"))
route("/site-checks", "post", "createSiteCheck", ref("SiteCheckCreated"), ref("SiteCheckCreate"), "201")
route("/site-checks/test", "post", "testSiteCheck", ref("SiteCheckTestResult"), ref("SiteCheckTestInput"))
route("/site-checks/{id}", "get", "getSiteCheck", ref("SiteCheckDetail"))
route("/site-checks/{id}", "put", "updateSiteCheck", ref("SiteCheck"), ref("SiteCheckUpdate"))
route("/site-checks/{id}", "delete", "deleteSiteCheck", obj({"deleted": B}, ["deleted"]))
route("/site-checks/{id}/check-in-url", "post", "rotateSiteCheckURL", ref("SiteCheckCreated"))
route("/status-pages", "get", "listStatusPages", ref("StatusPageList"))
route("/status-pages", "post", "createStatusPage", ref("StatusPage"), ref("StatusPageCreate"), "201")
route("/status-pages/{id}", "get", "getStatusPage", ref("StatusPage"))
route("/status-pages/{id}", "put", "updateStatusPage", ref("StatusPage"), ref("StatusPageUpdate"))
route("/status-pages/{id}", "delete", "deleteStatusPage", obj({"deleted": B}, ["deleted"]))
route("/public/status-pages/{slug}", "get", "getPublicStatusPage", ref("PublicStatusPage"))
paths["/public/status-pages/{slug}"]["get"]["security"] = []
for path in ["/site-checks", "/status-pages"]:
    paths[path]["get"]["parameters"] += check_scope
for path, method, text, description in [
    ("/site-checks", "get", "List site checks", "Requires deployments:read in the environment."),
    ("/site-checks", "post", "Create a site check", "An http check looks at an address from the Hakopod server. A job check waits for a job to call its secret address, which is returned once. Requires deployments:write."),
    ("/site-checks/test", "post", "Look at an address once", "Stores nothing and returns no page content. Requires deployments:write."),
    ("/site-checks/{id}", "get", "Show a site check with its history", "Requires deployments:read."),
    ("/site-checks/{id}", "put", "Change a site check", "The kind cannot change. A changed address starts from pending. Requires deployments:write."),
    ("/site-checks/{id}", "delete", "Delete a site check and its history", "Requires deployments:write."),
    ("/site-checks/{id}/check-in-url", "post", "Replace a job's secret address", "The old address stops working at once. The new one is returned once. Requires deployments:write."),
    ("/status-pages", "get", "List status pages", "Requires deployments:read in the environment."),
    ("/status-pages", "post", "Create a status page", "Requires deployments:write."),
    ("/status-pages/{id}", "get", "Show a status page's settings", "Requires deployments:read."),
    ("/status-pages/{id}", "put", "Change a status page", "Requires deployments:write."),
    ("/status-pages/{id}", "delete", "Delete a status page", "Its checks stay. Requires deployments:write."),
    ("/public/status-pages/{slug}", "get", "Read a published status page", "Needs no sign-in. It returns labels, states, daily uptime and outage times, never addresses or errors."),
]:
    paths[path][method]["summary"] = text
    paths[path][method]["description"] = description
