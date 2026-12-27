#!/usr/bin/env python3
"""Prove the Personal Agents (Rakazo) template on the named development cluster.

Deploys the smallest catalog model and the template, connected to each other,
signs in as the owner and lets an agent answer. Needs scripts/local-up.sh,
local-path storage, a running management API and about 8 GiB of memory for the
cluster. It leaves both applications running. No credential is printed.
"""

import argparse
import importlib.util
import json
import pathlib
import secrets
import time
import urllib.error
import urllib.request

spec = importlib.util.spec_from_file_location("models_acceptance", pathlib.Path(__file__).with_name("run-development-models-acceptance.py"))
base = importlib.util.module_from_spec(spec)
spec.loader.exec_module(base)
API, check, kubectl, namespace, step, wait = base.API, base.check, base.kubectl, base.namespace, base.step, base.wait

EMAIL, PASSWORD = "owner@example.com", secrets.token_urlsafe(24)
SCOPE = {"project": "demo", "environment": "development"}


class Rakazo:
    """A signed-in browser session, reached through the public ingress."""

    def __init__(self, ingress, host):
        self.ingress, self.host, self.cookies = ingress, host, {}

    def call(self, path, body=None, headers=None, timeout=60):
        sent = {"Host": self.host, "Origin": "https://" + self.host, "X-Forwarded-Proto": "https", "Content-Type": "application/json", **(headers or {})}
        if self.cookies and "Authorization" not in sent:
            sent["Cookie"] = "; ".join(f"{k}={v}" for k, v in self.cookies.items())
        request = urllib.request.Request(self.ingress + path, data=None if body is None else json.dumps(body).encode(), headers=sent)
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                for value in response.headers.get_all("Set-Cookie") or []:
                    name, _, rest = value.split(";")[0].partition("=")
                    self.cookies[name] = rest
                return response.status, response.read(4 << 20).decode(errors="replace")
        except urllib.error.HTTPError as error:
            return error.code, error.read(1 << 20).decode(errors="replace")
        except OSError as error:
            return 0, str(error)

    def rpc(self, name, value=None):
        status, body = self.call("/rpc/" + name, {} if value is None else {"json": value})
        if status != 200:
            raise SystemExit(f"FAILED: {name} answered {status}: {body[:400]}")
        return json.loads(body)["json"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-url", default="http://127.0.0.1:8080")
    parser.add_argument("--key-file", default=".local/admin-key")
    parser.add_argument("--kubeconfig", default=".local/kubeconfig")
    parser.add_argument("--ingress", default="http://127.0.0.1:18080")
    parser.add_argument("--app-domain", default="127.0.0.1.sslip.io")
    parser.add_argument("--catalog-id", default="qwen3-0.6b", help="a larger model answers better and more slowly")
    parser.add_argument("--context", type=int, default=16384)
    parser.add_argument("--expect", default="", help="text the answer must contain, for a model that is good enough")
    args = parser.parse_args()
    api = API(args.api_url, pathlib.Path(args.key_file).read_text().strip())
    model, app = "brain-" + base.RUN, "agents-" + base.RUN

    def deployed(d, seconds=1200):
        def probe():
            now = api.call("GET", f"/deployments/{d['id']}")
            if now["status"] in ("failed", "cancelled"):
                raise SystemExit(f"FAILED: deployment {now['status']}: {now.get('error')}")
            return now["status"] == "succeeded", now["status"]
        wait(f"deployment {d['id'][:8]} succeeded", probe, seconds)

    def run_model(name, context):
        request = {**SCOPE, "name": name, "catalog_id": args.catalog_id, "quant": "Q4_K_M", "context": context}
        plan = api.call("POST", "/models/plan", request)
        check(plan["fit"]["verdict"] == "fits", f"a model with {context} tokens of context fits")
        return api.call("POST", "/models", {"request": request, "plan_digest": plan["plan_digest"]})

    def options(name, site="https://agents.example.test"):
        return {**SCOPE, "name": app, "public": True, "storage_gib": 5, "site_url": site,
                "values": {"owner-email": EMAIL, "model-source": "hakopod", "model-name": name}}

    refused = api.call("POST", "/templates/rakazo/plan", options("missing-model"), want=(400,))
    check("no running model" in json.dumps(refused), "an unknown model is refused with a reason")
    m = run_model(model, args.context)

    def model_ready():
        now = api.call("GET", f"/models/{m['id']}")
        if now["status"] == "error":
            raise SystemExit(f"FAILED: model error {now.get('error_code')}: {now.get('message')}")
        return now["status"] == "ready", now["status"]
    wait("the model is ready", model_ready, 900)

    plan = api.call("POST", "/templates/rakazo/plan", options(model))
    check(plan["spec"]["services"]["worker"]["env"]["RAKAZO_LOCAL_CONTEXT_WINDOW"] == str(args.context), "the plan uses the model's own context")
    for name in plan["required_secrets"]:
        body = {**SCOPE, "application": app, **({"value": PASSWORD} if name == "owner-password" else {"generate": True})}
        scope = "&".join(f"{k}={v}" for k, v in {**SCOPE, "application": app}.items())
        api.call("PUT", f"/templates/rakazo/secrets/{name}?{scope}", {k: body[k] for k in ("value", "generate") if k in body}, want=(200, 201, 204))
    d = api.call("POST", "/templates/rakazo/deploy", {"configuration": plan["configuration"], "toml": plan["toml"], "expected_revision": plan["expected_revision"]})
    deployed(d)
    identity = d["application_id"]

    # Agents refuse any address but their own, so give them the generated one.
    host = "main-" + namespace(identity)[3:15] + "." + args.app_domain
    site = Rakazo(args.ingress, host)
    wait("an address that was not configured is refused", lambda: (lambda s: (s == 403, s))(site.call("/")[0]), 60)
    text = json.dumps(api.call("GET", f"/applications/{identity}")["spec"]).replace("agents.example.test", host)
    plan = api.call("POST", "/plan", {**SCOPE, "spec": json.loads(text)})
    deployed(api.call("POST", "/deployments", {**SCOPE, "spec": plan["spec"], "expected_revision": plan["expected_revision"]}))
    status, page = wait("the web page loads", lambda: (lambda r: (r[0] == 200, r))(site.call("/")), 120)
    check("<html" in page.lower(), "the page is the application")

    status, _ = Rakazo(args.ingress, host).call("/api/auth/sign-up/email", {"name": "x", "email": "someone@example.com", "password": PASSWORD})
    check(status >= 400, f"public sign-up is closed ({status})")
    status, _ = Rakazo(args.ingress, host).call("/api/auth/sign-in/email", {"email": EMAIL, "password": "wrong-password-123"})
    check(status == 401, "a wrong password is refused")
    status, body = site.call("/api/auth/sign-in/email", {"email": EMAIL, "password": PASSWORD})
    check(status == 200, f"the owner signs in ({status} {body[:120] if status != 200 else ''})")
    status, _ = site.call("/api/auth/confirm-identity", {"password": PASSWORD})
    check(status == 200, "the owner confirms their identity")
    bot = site.rpc("bots/create", {"name": "Helper", "instructions": "Answer in one short sentence."})
    auth = {"Authorization": "Bearer " + site.rpc("apiKeys/create", {"name": "acceptance"})["key"]}
    status, _ = site.call("/api/v1/models", headers={"Authorization": "Bearer wrong"})
    check(status == 401, "a wrong API key is refused")

    def ask(text):
        began = time.monotonic()
        status, body = site.call("/api/v1/tasks", {"bot": bot["id"], "input": text}, auth)
        check(status in (200, 201, 202), f"a task starts ({status} {body[:200] if status >= 300 else ''})")
        task = json.loads(body)

        def settled():
            time.sleep(5)  # Rakazo allows a key 60 requests a minute
            status, now = site.call("/api/v1/tasks/" + task["id"], headers=auth)
            if status != 200:
                return False, (status, now[:200])
            now = json.loads(now)
            return now["status"] != "working", {k: now[k] for k in ("status", "output", "error", "question")}
        result = wait("the agent's turn ends", settled, 2400)
        step(f"answer after {time.monotonic() - began:.0f}s: {json.dumps(result)[:600]}")
        return result

    # A new agent first greets its owner and asks what it is for.
    greeting = ask("Hello")
    answer = ask("What is the capital of France?")
    usage = kubectl(args, "-n", namespace(identity), "exec", "deploy/db", "--", "psql", "-U", "rakazo", "-d", "rakazo", "-Atc",
                    'select provider, model, "inputTokens", "outputTokens" from usage_records order by "createdAt"', ok=False)
    step("model usage (provider|model|input|output tokens): " + " ; ".join(usage.split("\n")))
    check(greeting["status"] in ("completed", "needs_input"), "the agent greeted its owner with the Hakopod model")
    check(answer["status"] in ("completed", "needs_input"), "the agent's second turn used the Hakopod model")

    reset = kubectl(args, "-n", namespace(identity), "exec", "deploy/api", "--", "node", "dist/cli/admin.js", "account",
                    "password-reset", EMAIL, "--generate", "--json", ok=False)
    status, _ = Rakazo(args.ingress, host).call("/api/auth/sign-in/email", {"email": EMAIL, "password": PASSWORD})
    check(status == 401, "a password reset from the server ends the old password")
    fresh = json.loads(reset[reset.index("{"):])["password"]
    status, _ = Rakazo(args.ingress, host).call("/api/auth/sign-in/email", {"email": EMAIL, "password": fresh})
    check(status == 200, "the owner signs in with the new password")

    pods = json.loads(kubectl(args, "-n", namespace(identity), "get", "pods", "-o", "json"))["items"]
    restarts = {p["metadata"]["labels"].get("hakopod.io/service"): sum(c["restartCount"] for c in p["status"].get("containerStatuses", [])) for p in pods}
    check(not any(restarts.values()), f"nothing restarted: {restarts}")
    step(kubectl(args, "-n", namespace(identity), "top", "pods", ok=False))
    # Last, because a small model can answer badly in an installation that works.
    if args.expect:
        check(answer["status"] == "completed" and args.expect in answer["output"], f"the answer contains {args.expect}")
        step("PASSED")
    else:
        step("PASSED (the answer itself was not judged)")


if __name__ == "__main__":
    main()
