# Site checks review page

Synthetic data only. Nothing here talks to an installation, and unknown requests are blocked.

```
node web/review/site-checks/server.mjs
```

Open these on `http://127.0.0.1:4208`. The `fixture` value is remembered for the tab, so every
address names it. Choose the light theme with the account menu, or
`localStorage.setItem('hakopod-theme', 'light')`.

| View | Address |
| --- | --- |
| List with every state | `/checks?project=shop&environment=staging&fixture=ready` |
| Empty list | `/checks?project=shop&environment=staging&fixture=empty` |
| Read-only list | `/checks?project=shop&environment=staging&fixture=readonly` |
| List that cannot load | `/checks?project=shop&environment=staging&fixture=error` |
| New site with a test result | `/checks/new?project=shop&environment=staging&kind=http&url=https%3A%2F%2Fshop.example.com&act=test&fixture=ready` |
| Failed test | `/checks/new?project=shop&environment=staging&kind=http&url=https%3A%2F%2Fdown.example.com&act=test&fixture=ready` |
| Save that fails (press Add site) | `/checks/new?project=shop&environment=staging&kind=http&url=https%3A%2F%2Fshop.example.com&fixture=save-fails` |
| New job | `/checks/new?project=shop&environment=staging&kind=job&fixture=ready` |
| Job address shown once | `/checks/new?project=shop&environment=staging&kind=job&act=job&fixture=ready` |
| Detail, 90 days, 3 outages | `/checks/check-down?project=shop&environment=staging&fixture=ready` |
| Detail of a job without calls | `/checks/check-pending?project=shop&environment=staging&fixture=ready` |
| Detail of a job that was resumed | `/checks/check-resumed?project=shop&environment=staging&fixture=ready` |
| Edit | `/checks/check-up/edit?project=shop&environment=staging&fixture=ready` |
| Status pages | `/checks?project=shop&environment=staging&tab=status-pages&fixture=ready` |
| Status page editor | `/checks/status-pages/page-1?project=shop&environment=staging&fixture=ready` |
| Editor, listed networks only | `/checks/status-pages/page-1?project=shop&environment=staging&fixture=restricted` |
| New status page | `/checks/status-pages/new?project=shop&environment=staging&fixture=ready` |
| Public page, all states | `/status/shop-up`, `/status/shop-down`, `/status/shop-unknown`, `/status/shop-offline`, `/status/shop-missing` |
| Alarm that links to a check | `/alarms?fixture=ready` |
