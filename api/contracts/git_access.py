"""Who may use the Git connections of the installation, and for which repositories."""
schemas["AllowedRepository"] = obj({"id": S, "connection_id": S, "provider": {"type": "string", "enum": ["github", "gitlab"]}, "repository": S, "project": S, "created_at": T}, ["id", "connection_id", "provider", "repository", "project", "created_at"])
schemas["BuildToReview"] = obj({
    "id": S, "project": S, "environment": S, "name": S, "service": S, "repository": S,
    "approved_by": {**S, "description": "The person who installed the build. Empty when Hakopod cannot tell."},
    "stopped": {**B, "description": "An upgrade ended the installation. Pushes do not build until an administrator installs the build again."},
}, ["id", "project", "environment", "name", "service", "repository", "approved_by", "stopped"])
setting = {**B, "description": "Lets project administrators connect every repository that a connection of the installation reaches, and install builds in it. Off by default."}
schemas["GitAccess"] = obj({"projects_may_connect": setting, "revision": I, "repositories": array(ref("AllowedRepository")), "builds_to_review": array(ref("BuildToReview"))}, ["projects_may_connect", "revision", "repositories", "builds_to_review"])
schemas["GitAccessSettings"] = obj({"projects_may_connect": setting, "revision": I}, ["projects_may_connect", "revision"])
schemas["GitAccessSettingsInput"] = obj({"projects_may_connect": setting, "expected_revision": I}, ["projects_may_connect", "expected_revision"])
schemas["AllowedRepositoryInput"] = obj({"connection_id": S, "repository": {**S, "description": "owner/repository, or a nested GitLab path"}, "project": S}, ["connection_id", "repository", "project"])
schemas["ProjectGitConnection"] = obj({
    "id": S, "name": S, "provider": {"type": "string", "enum": ["github", "gitlab"]},
    "any_repository": {**B, "description": "You may connect every repository that this connection reaches."},
    "repositories": {**array(S), "description": "Repositories that are approved for the project, at most 200."},
}, ["id", "name", "provider", "any_repository", "repositories"])
route("/git/project-connections", "get", "listProjectGitConnections", items("ProjectGitConnection"), scope=True)
route("/settings/git-access", "get", "getGitAccess", ref("GitAccess"))
route("/settings/git-access", "put", "putGitAccessSettings", ref("GitAccessSettings"), ref("GitAccessSettingsInput"))
route("/settings/git-access/repositories", "post", "allowGitRepository", ref("AllowedRepository"), ref("AllowedRepositoryInput"), "201")
route("/settings/git-access/repositories/{id}", "delete", "disallowGitRepository", obj({"ok": B}, ["ok"]))
for path, method, summary, text in [
    ("/git/project-connections", "get", "List the Git connections you can use in a project", "The connections and repositories you can choose for sources and builds of this project. Needs deployments:write."),
    ("/settings/git-access", "get", "Get who may use the installation's Git connections", "The setting, the repositories that administrators allowed for a project, and builds to review: those that an upgrade stopped, and installed ones that no present installation administrator approved. Needs an installation administrator."),
    ("/settings/git-access", "put", "Change who may use the installation's Git connections", "Needs an installation administrator and the revision you loaded."),
    ("/settings/git-access/repositories", "post", "Allow a repository for a project", "The project may read this repository through a connection of the installation, and use it in sources and builds. Installing a build still needs an installation administrator."),
    ("/settings/git-access/repositories/{id}", "delete", "Stop allowing a repository for a project", "The project can no longer use it in new sources and builds, unless an administrator also connected it to one of its applications or installed a build with it. Applications and installed builds that already use the repository keep it."),
]:
    paths[path][method].update(summary=summary, description=text)
