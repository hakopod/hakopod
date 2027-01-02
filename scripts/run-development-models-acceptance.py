#!/usr/bin/env python3
"""Prove Hakopod Models end to end on the named development cluster.

Deploys the smallest catalog model through the management API, calls it from a
connected application with the injected variables, breaks and restarts it, then
removes everything it created. Needs scripts/local-up.sh, local-path storage and
a running management API. No credential is printed.

Creating a model key needs a credential with agent:credentials, which the
bootstrap key does not have. On a fresh development installation the script sets
up the owner account and lets that owner issue such a key for the run. On an
installation that already has an owner, pass one with --credential-key-file.
"""

import argparse
import hashlib
import json
import os
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.request

CONTEXT = "k3d-hakopod-dev"
CONSUMER = "docker.io/library/alpine@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc"
RUN = secrets.token_hex(3)
MODEL, APP, OTHER = f"tiny-{RUN}", f"chat-{RUN}", f"outsider-{RUN}"
started = time.monotonic()


def namespace(application):
    return "hp-" + hashlib.sha256(application.encode()).hexdigest()[:32]


def step(text):
    print(f"[{time.monotonic() - started:6.1f}s] {text}", flush=True)


def check(condition, text):
    if not condition:
        raise SystemExit(f"FAILED: {text}")
    step(f"ok: {text}")


class API:
    def __init__(self, base, key):
        self.base, self.key = base.rstrip("/") + "/api/v1", key

    def call(self, method, path, body=None, want=(200, 201, 202)):
        request = urllib.request.Request(self.base + path, method=method, data=None if body is None else json.dumps(body).encode(), headers={
            "Authorization": "Bearer " + self.key, "Content-Type": "application/json", "Idempotency-Key": secrets.token_hex(16)})
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                status, data = response.status, response.read(4 << 20)
        except urllib.error.HTTPError as error:
            status, data = error.code, error.read(1 << 20)
        value = json.loads(data) if data else {}
        if status not in want:
            raise SystemExit(f"FAILED: {method} {path} answered {status}: {json.dumps(value)[:600]}")
        return value


def credential_key(api, path, origin):
    """Return a key that may create credentials, issued by the development owner."""
    if os.path.exists(path):
        with open(path) as file:
            return file.read().strip()

    def post(route, body, headers):
        request = urllib.request.Request(api.base + route, method="POST", data=json.dumps(body).encode(), headers={
            "Content-Type": "application/json", "Origin": origin, "Idempotency-Key": secrets.token_hex(16), **headers})
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                return json.loads(response.read(1 << 20)), response.headers
        except urllib.error.HTTPError as error:
            raise SystemExit(f"FAILED: {route} answered {error.code}. If this installation already has an owner, pass --credential-key-file.") from None

    owner = {"name": "Models acceptance", "email": "models-acceptance@example.com", "password": secrets.token_urlsafe(32)}
    _, headers = post("/auth/setup", owner, {"Authorization": "Bearer " + api.key})
    cookie = headers["Set-Cookie"].split(";")[0]
    expires = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 6 * 3600))
    issued, _ = post("/keys", {"name": f"models-acceptance-{RUN}", "permissions": ["admin", "agent:admin", "agent:credentials"], "expires_at": expires}, {"Cookie": cookie})
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as file:
        file.write(issued["key"])
    return issued["key"]


def blocked(output):
    return "HTTP/1.1" not in output and any(text in output for text in ("timed out", "refused", "unreachable"))


def kubectl(args, *command, timeout=60, ok=True):
    result = subprocess.run(["kubectl", "--kubeconfig", args.kubeconfig, "--context", CONTEXT, *command], capture_output=True, text=True, timeout=timeout)
    if ok and result.returncode:
        raise SystemExit(f"FAILED: kubectl {command[0]}: {result.stderr[:400]}")
    return result.stdout


def wait(text, probe, seconds):
    deadline, last = time.monotonic() + seconds, None
    while time.monotonic() < deadline:
        done, last = probe()
        if done:
            step(f"ok: {text}")
            return last
        time.sleep(2)
    raise SystemExit(f"FAILED: {text} within {seconds}s; last seen: {str(last)[:500]}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-url", default=os.environ.get("HAKOPOD_API_URL", "http://127.0.0.1:8080"))
    parser.add_argument("--key-file", default=".local/admin-key")
    parser.add_argument("--credential-key-file", default=".local/models-acceptance-key")
    parser.add_argument("--web-origin", default=os.environ.get("HAKOPOD_WEB_ORIGIN", "http://localhost:3000"))
    parser.add_argument("--kubeconfig", default=".local/kubeconfig")
    parser.add_argument("--project", default="demo")
    parser.add_argument("--environment", default="development")
    parser.add_argument("--ingress", default="http://127.0.0.1:18080")
    parser.add_argument("--image", default=CONSUMER)
    args = parser.parse_args()
    with open(args.key_file) as file:
        api = API(args.api_url, file.read().strip())
    privileged = API(args.api_url, credential_key(api, args.credential_key_file, args.web_origin))
    scope = {"project": args.project, "environment": args.environment}

    def model(value):
        return api.call("GET", f"/models/{value}")

    def ready(value, seconds=900):
        def probe():
            m = model(value)
            if m["status"] == "error":
                raise SystemExit(f"FAILED: model error {m.get('error_code')}: {m.get('message')} {m.get('next_step')}")
            return m["status"] == "ready", (m["status"], m["progress"])
        wait("the model is ready", probe, seconds)

    def deployed(deployment):
        def probe():
            d = api.call("GET", f"/deployments/{deployment['id']}")
            if d["status"] in ("failed", "cancelled"):
                raise SystemExit(f"FAILED: deployment {d['status']}: {d.get('error')}")
            return d["status"] == "succeeded", d["status"]
        wait(f"deployment {deployment['id'][:8]} succeeded", probe, 300)

    def deploy(name):
        spec = {"schema_version": 1, "name": name, "services": {"web": {"image": args.image, "command": ["sleep", "infinity"], "run_as_user": 10001, "port": 0}}}
        plan = api.call("POST", "/plan", {**scope, "spec": spec})
        d = api.call("POST", "/deployments", {**scope, "spec": plan["spec"], "expected_revision": plan["expected_revision"]})
        deployed(d)
        return d["application_id"]

    def shell(application, script, timeout=120):
        """Run a script in the application's own container. Output never includes the key."""
        pods = json.loads(kubectl(args, "-n", namespace(application), "get", "pods", "-l", "hakopod.io/service=web", "-o", "json"))["items"]
        running = [p for p in pods if p["status"].get("phase") == "Running" and not p["metadata"].get("deletionTimestamp")]
        if not running:
            raise SystemExit(f"FAILED: {application} has no running pod to test from")
        return kubectl(args, "-n", namespace(application), "exec", running[-1]["metadata"]["name"], "--", "sh", "-c", script, timeout=timeout, ok=False)

    def chat(route, seconds=90, text="Say hi"):
        body = json.dumps({"model": route, "max_tokens": 8, "messages": [{"role": "user", "content": text}]})
        return (f"wget -S -T {seconds} -qO- --header \"Authorization: Bearer $OPENAI_API_KEY\" --header 'Content-Type: application/json' "
                f"--post-data '{body}' \"$OPENAI_BASE_URL/chat/completions\" 2>&1")

    def volumes(application):
        return json.loads(kubectl(args, "-n", namespace(application), "get", "pvc", "-o", "json", ok=False) or '{"items":[]}')["items"]

    # No-fit: refused with a reason, and nothing is created.
    before = len(api.call("GET", "/models?" + "&".join(f"{k}={v}" for k, v in scope.items()))["items"])
    big = {**scope, "name": f"big-{RUN}", "catalog_id": "mistral-small3.2-24b", "quant": "Q4_K_M", "context": 131072}
    plan = api.call("POST", "/models/plan", big)
    check(plan["fit"]["verdict"] == "does_not_fit" and plan["fit"]["reasons"], "a model that cannot fit is explained in the plan")
    refused = api.call("POST", "/models", {"request": big, "plan_digest": plan["plan_digest"]}, want=(409,))
    check("fit" in refused["error"]["code"], "deploying it is refused")
    check(len(api.call("GET", "/models?" + "&".join(f"{k}={v}" for k, v in scope.items()))["items"]) == before, "nothing was created")

    request = {**scope, "name": MODEL, "catalog_id": "qwen3-0.6b", "quant": "Q4_K_M"}
    plan = api.call("POST", "/models/plan", request)
    check(plan["fit"]["verdict"] == "fits", "the smallest model fits")
    m = api.call("POST", "/models", {"request": request, "plan_digest": plan["plan_digest"]})
    again = api.call("POST", "/models", {"request": request, "plan_digest": plan["plan_digest"]}, want=(202, 409))
    check(again.get("id", m["id"]) == m["id"], "deploying it twice does not create a second model")
    ready(m["id"])
    m = model(m["id"])
    engine = namespace(m["application_id"])

    # Connect one application, not the other.
    app, other = deploy(APP), deploy(OTHER)
    connection = {"application_id": app, "service": "web", "model_variable": "OPENAI_MODEL"}
    review = api.call("POST", f"/models/{m['id']}/connection-plan", connection)
    check({"environment", "key"} <= {e["kind"] for e in review["effects"]}, "the application's plan shows the variables and the key")
    deployed(api.call("POST", f"/models/{m['id']}/connect", {"connection": connection, "plan_digest": review["plan_digest"], "confirm_application": APP}))
    answer = wait("the application gets a chat completion with its injected variables", lambda: (lambda out: ('"choices"' in out, out[-400:]))(shell(app, chat(MODEL))), 240)
    check(shell(app, "printf %s \"$OPENAI_MODEL\"") == MODEL, "the optional model name variable is set")
    step("answer: " + answer[-160:].replace("\n", " "))
    check("401" in shell(app, "OPENAI_API_KEY=wrong; " + chat(MODEL)), "a wrong key is refused")

    def refused():
        answer = shell(app, chat("another-model"))
        if "HTTP/1.1 200" in answer or '"choices"' in answer:
            raise SystemExit("FAILED: a model outside the key answered: " + answer[-300:])
        return "HTTP/1.1 403" in answer, answer[-300:]

    # While the gateway rolls out, its old pod still answers too. It does not know the key yet: 401.
    wait("a model outside the key is refused", refused, 60)
    # A refused or dropped connection is the proof; any HTTP answer is a leak.
    check(blocked(shell(app, f"wget -S -T 5 -qO- http://engine.{engine}.svc.cluster.local:11434/api/version 2>&1")), "the application cannot reach the engine directly")
    check(blocked(shell(other, f"wget -S -T 5 -qO- {m['internal_url']}/models 2>&1")), "an unconnected application cannot reach the gateway")
    listed = json.dumps([api.call("GET", f"/models/{m['id']}/keys"), api.call("GET", f"/models/{m['id']}/connections"), api.call("GET", f"/applications/{app}")])
    check("sk-hakopod-" not in listed, "no list or application response contains a key")
    api.call("DELETE", f"/models/{m['id']}", {"confirm_name": MODEL, "weights": "delete"}, want=(409,))
    step("ok: a connected model cannot be deleted")

    # Public route, on and off again.
    gateway = api.call("GET", "/model-gateway")
    asked = {"name": "acceptance", "requests_per_minute": 3}
    api.call("POST", f"/models/{m['id']}/keys", asked, want=(403,))
    step("ok: a key without the credential permission cannot create model keys")
    created = privileged.call("POST", f"/models/{m['id']}/keys", asked)
    key, host = created["value"], None

    def switch(public):
        plan = api.call("POST", "/model-gateway/plan", {"public": public})
        api.call("POST", "/model-gateway/deploy", {"public": public, "plan_digest": plan["plan_digest"]})
        return plan

    def outside(path, body=None, token=None):
        request = urllib.request.Request(args.ingress + path, data=None if body is None else json.dumps(body).encode(), headers={"Host": host, "Content-Type": "application/json", **({"Authorization": "Bearer " + token} if token else {})})
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                return response.status
        except urllib.error.HTTPError as error:
            return error.code
        except OSError:
            return 0

    if not gateway["public"]:
        switch(True)
        host = api.call("GET", "/model-gateway")["hostname"]
        body = {"model": MODEL, "max_tokens": 4, "messages": [{"role": "user", "content": "hi"}]}
        wait("the public address asks for a key", lambda: (lambda s: (s == 401, s))(outside("/v1/models")), 240)
        wait("the public address answers with a key", lambda: (lambda s: (s == 200, s))(outside("/v1/chat/completions", body, key)), 240)
        check(429 in [outside("/v1/chat/completions", body, key) for _ in range(5)], "the key's request limit holds")
        check(all(outside(path, None, key) in (404, 503) for path in ("/", "/ui", "/config_dump", "/v1/messages")), "no other path is public")
        switch(False)
        wait("the public address is gone after turning it off", lambda: (lambda s: (s in (404, 503), s))(outside("/v1/models")), 240)
    api.call("DELETE", f"/models/{m['id']}/keys/{created['key']['id']}")

    # Long, different conversations stay inside the model's memory limit.
    selection = model(m["id"])["selection"]
    for n in range(selection.get("parallel_requests", 1) + 4):
        text = f"Conversation {n}. " + " ".join(f"Room {i} has {i * (n + 3) % 97} red chairs." for i in range(selection["context"] // 11))
        answer = shell(app, chat(MODEL, 300, text), 320)
        if '"choices"' not in answer:
            raise SystemExit(f"FAILED: long conversation {n + 1} got no answer: {answer[-300:]}")
    engines = json.loads(kubectl(args, "-n", engine, "get", "pods", "-o", "json"))["items"]
    step(f"ok: {n + 1} long conversations are answered")
    check(not sum(c["restartCount"] for p in engines for c in p["status"].get("containerStatuses", [])), "the engine did not run out of memory")

    # Engine crash: recovers from the files on disk.
    claim = volumes(m["application_id"])[0]["metadata"]["uid"]
    kubectl(args, "-n", engine, "delete", "pod", "--all", "--wait=true", timeout=90)
    wait("the model leaves ready or reloads after its engine is killed", lambda: (lambda s: (s != "ready", s))(model(m["id"])["status"]), 60)
    ready(m["id"], 300)
    wait("the application gets answers again", lambda: (lambda out: ('"choices"' in out, out[-300:]))(shell(app, chat(MODEL))), 120)
    check(volumes(m["application_id"])[0]["metadata"]["uid"] == claim, "the weights volume was kept")

    # Disconnect revokes the key.
    held = shell(app, "printf %s \"$OPENAI_API_KEY\"")
    connection["disconnect"] = True
    review = api.call("POST", f"/models/{m['id']}/connection-plan", connection)
    deployed(api.call("POST", f"/models/{m['id']}/connect", {"connection": connection, "plan_digest": review["plan_digest"], "confirm_application": APP}))
    check(shell(app, "printf %s \"$OPENAI_API_KEY$OPENAI_BASE_URL$OPENAI_MODEL\"") == "", "disconnecting removes the variables")

    def revoked():
        files = json.loads(api.call("GET", f"/applications/{gateway_app()}")["spec"]["services"]["gateway"]["files"]["config"]["content"])
        return "sha256:" + hashlib.sha256(held.encode()).hexdigest() not in json.dumps(files), len(files["llm"]["policies"]["apiKey"]["keys"])

    def gateway_app():
        return api.call("GET", "/model-gateway")["application_id"]

    check(held.startswith("sk-hakopod-"), "the application had its own key")
    wait("the gateway no longer accepts the key", revoked, 120)

    # Stop with weights kept, start without a download, then delete everything.
    api.call("DELETE", f"/models/{m['id']}", {"confirm_name": MODEL, "weights": "keep"})
    wait("the model is stopped", lambda: (lambda s: (s == "stopped", s))(model(m["id"])["status"]), 180)
    check(volumes(m["application_id"])[0]["metadata"]["uid"] == claim, "stopping kept the weights")
    plan = api.call("POST", f"/models/{m['id']}/plan", {})
    check(plan["fit"]["weights_cached"], "the plan says the weights are already on disk")
    api.call("POST", f"/models/{m['id']}/deploy", {"plan_digest": plan["plan_digest"]})
    ready(m["id"], 300)
    for _ in range(2):
        api.call("DELETE", f"/models/{m['id']}", {"confirm_name": MODEL, "weights": "delete"})
    wait("the model is deleted", lambda: (lambda s: (s == "deleted", s))(model(m["id"])["status"]), 180)
    api.call("DELETE", f"/models/{m['id']}", {"confirm_name": MODEL, "weights": "delete"})
    wait("its workload and volume are gone", lambda: (lambda left: (not left, left))([p["metadata"]["name"] for p in volumes(m["application_id"])]), 240)
    step("PASSED")


if __name__ == "__main__":
    sys.exit(main())
