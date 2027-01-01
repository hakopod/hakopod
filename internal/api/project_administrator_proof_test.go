package api_test

import (
	"strconv"
	"testing"
	"time"
)

// A key or a person that administers a project outlives the password reset of
// whoever added it.
func TestPasswordAloneCannotAppointProjectAdministrators(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.grantAccess(owner, "teams", "multi_team", "project_rbac", "invitations")
	_, helper := h.member(owner, "helper@example.test")
	managerToken, manager := h.member(owner, "manager@example.test")
	h.call("PUT", "/projects/demo/members", owner, map[string]any{"identity_id": manager, "role": "admin"}, 200)
	quiet := h.call("POST", "/teams", owner, map[string]any{"name": "Quiet"}, 201)["id"].(string)
	strong := h.call("POST", "/teams", owner, map[string]any{"name": "Strong"}, 201)["id"].(string)
	h.call("PUT", "/projects/demo/members", owner, map[string]any{"team_id": strong, "role": "admin"}, 200)

	projectKey := func(permissions ...string) map[string]any {
		return map[string]any{"name": "key", "project": "demo", "environment": "development", "permissions": permissions, "expires_at": time.Now().Add(time.Hour)}
	}
	expires := map[string]any{"expires_at": time.Now().Add(time.Hour)}
	metadata := func(v map[string]any) string { return v["metadata"].(map[string]any)["id"].(string) }
	// Without a factor there is nothing to prove.
	adminKey := metadata(h.call("POST", "/keys", owner, projectKey("admin"), 201))
	plainKey := metadata(h.call("POST", "/keys", owner, projectKey("deployments:read"), 201))
	invite := func(email, role string) map[string]any { return map[string]any{"email": email, "role": role} }
	h.call("POST", "/projects/demo/invites", managerToken, invite("first@example.test", "admin"), 201)

	machine := h.call("POST", "/keys", owner, map[string]any{"name": "agent", "permissions": []string{"admin", "agent:admin", "agent:credentials"}, "expires_at": time.Now().Add(time.Hour)}, 201)["key"].(string)
	const ownerPassword = "correct horse battery staple"
	passkey, _ := h.addPasskey(owner, ownerPassword)
	managerKey, _ := h.addPasskey(managerToken, memberPassword)
	stolen, stolenManager := h.login("owner@example.test", ownerPassword), h.login("manager@example.test", memberPassword)

	type step struct {
		method, path string
		body         map[string]any
		want         int
	}
	forManager := []step{
		{"POST", "/projects/demo/invites", invite("second@example.test", "admin"), 201},
		{"PUT", "/projects/demo/members", map[string]any{"identity_id": helper, "role": "admin"}, 200},
	}
	appoint := append([]step{
		{"POST", "/keys", projectKey("admin"), 201},
		{"PUT", "/projects/demo/members", map[string]any{"team_id": quiet, "role": "admin"}, 200},
		{"PUT", "/teams/" + strong + "/members/" + helper, map[string]any{"role": "member"}, 200},
		{"PUT", "/teams/" + strong + "/members/" + helper, map[string]any{"role": "admin"}, 200},
		{"POST", "/teams/" + strong + "/invites", invite("third@example.test", "member"), 201},
	}, forManager...)
	refuse := func(token string, steps []step) {
		t.Helper()
		for _, v := range steps {
			if code := h.answerCode(v.method, v.path, token, v.body); code != unproven {
				t.Errorf("%s %s %v with the password alone: %s", v.method, v.path, v.body, code)
			}
		}
	}
	refuse(stolen, append([]step{{"POST", "/keys/" + adminKey + "/rotate", expires, 201}}, appoint...))
	refuse(stolenManager, forManager)

	// Other roles and keys, and taking access away, stay as they were.
	for _, v := range []step{
		{"POST", "/keys", projectKey("deployments:read"), 201},
		{"POST", "/keys/" + plainKey + "/rotate", expires, 201},
		{"POST", "/projects/demo/invites", invite("fourth@example.test", "developer"), 201},
		{"PUT", "/projects/demo/members", map[string]any{"identity_id": helper, "role": "viewer"}, 200},
		{"PUT", "/projects/demo/members", map[string]any{"team_id": quiet, "role": "developer"}, 200},
		{"PUT", "/teams/" + quiet + "/members/" + helper, map[string]any{"role": "member"}, 200},
		{"PUT", "/teams/" + quiet + "/members/" + helper, map[string]any{"role": ""}, 200},
		{"PUT", "/projects/demo/members", map[string]any{"team_id": quiet, "role": ""}, 200},
	} {
		h.call(v.method, v.path, stolen, v.body, v.want)
	}
	h.verifyPasskey(stolen, passkey, h.call("GET", "/me", stolen, nil, 200)["id"].(string), 200)
	h.verifyPasskey(stolenManager, managerKey, manager, 200)
	for i, token := range []string{stolen, machine} {
		for _, v := range appoint {
			if email, ok := v.body["email"].(string); ok {
				v.body["email"] = strconv.Itoa(i) + email
			}
			h.call(v.method, v.path, token, v.body, v.want)
		}
	}
	for _, v := range forManager {
		if v.body["email"] != nil {
			v.body["email"] = "manager-invite@example.test"
		}
		h.call(v.method, v.path, stolenManager, v.body, v.want)
	}
}
