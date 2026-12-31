# Interface coverage inventory

Contract operations: 463. Literal dashboard calls: 500.

This is source coverage. It is not runtime verification. Dynamic and alternate transports require manual review.

| Operation | Method and path | Current interface | Dashboard call sites |
| --- | --- | --- | --- |
| acceptHumanInvite | POST /auth/invites/accept | human or protocol prerequisite | No literal typed call |
| acceptManagedPlatform | POST /managed-platforms/operations | generic scoped invocation | web/src/routes/platforms.new.tsx:343<br>web/src/routes/platforms.$platformId.delete.tsx:49 |
| acceptManagedPlatformRecovery | POST /managed-platform-recovery/operations | generic scoped invocation | web/src/components/platform-recovery.tsx:199 |
| acknowledgeAlarm | POST /alarms/{id}/acknowledge | generic scoped invocation | No literal typed call |
| activateLicense | PUT /license | separate installation invocation | web/src/components/license-settings.tsx:138 |
| allowGitRepository | POST /settings/git-access/repositories | separate installation invocation | web/src/components/git-access.tsx:200 |
| applicationProvenance | GET /applications/{id}/provenance | generic scoped invocation | No literal typed call |
| applyLegacyExternalDatabaseBindingReview | POST /external-databases/{id}/connect | generic scoped invocation | web/src/routes/databases.external.$externalDatabaseId.connect.tsx:63 |
| applySecurityFix | POST /applications/{id}/security/apply | generic scoped invocation | web/src/lib/security.ts:55 |
| approveAgentApproval | POST /agent-approvals/{id}/approve | human or protocol prerequisite | No literal typed call |
| approveDeviceAuthorization | POST /auth/device/approve | human or protocol prerequisite | web/src/routes/login.device.tsx:53<br>web/src/routes/login.authorize.tsx:95 |
| attachServiceTLS | POST /applications/{id}/services/{service}/tls | generic scoped invocation | web/src/components/tls-settings.tsx:448 |
| attestDatabaseInspection | POST /databases/{id}/inspect | generic scoped invocation | web/src/components/database-inspection.tsx:30 |
| beginDomainVerification | POST /applications/{id}/domains | generic scoped invocation | web/src/routes/applications.$applicationId.domains.tsx:580 |
| beginPasskeyLogin | POST /auth/passkeys/login/start | human or protocol prerequisite | web/src/components/auth-screen.tsx:221 |
| beginPasskeyRegistration | POST /auth/passkeys/register/start | human or protocol prerequisite | web/src/components/account-settings.tsx:658 |
| beginPasskeyVerification | POST /auth/passkeys/verify/start | human or protocol prerequisite | web/src/components/account-settings.tsx:521 |
| beginTOTP | POST /auth/mfa/totp/start | human or protocol prerequisite | web/src/components/account-settings.tsx:631 |
| buildActionsCapacityImage | POST /settings/actions-capacity/{name}/build-image | separate installation invocation | web/src/components/actions-capacity-settings.tsx:262 |
| callSandboxSession | POST /applications/{id}/services/{service}/sessions/{session}/call | dedicated workflow | No literal typed call |
| cancelActionsJob | POST /applications/{id}/actions/{service}/jobs/{slot}/cancel | generic scoped invocation | web/src/lib/actions-cancellation.ts:72 |
| cancelBackup | POST /backups/{id}/cancel | generic scoped invocation | web/src/routes/backups.$jobId.tsx:214 |
| cancelDeployment | POST /deployments/{id}/cancel | dedicated workflow | web/src/routes/deployments.$deploymentId.tsx:565 |
| cancelJobInvocation | POST /applications/{id}/services/{service}/invocations/{invocation}/cancel | dedicated workflow | No literal typed call |
| cancelManagedPlatformRecoveryOperation | POST /managed-platform-recovery-operations/{id}/cancel | generic scoped invocation | web/src/components/platform-recovery.tsx:451 |
| cancelPlatformMigration | POST /migrations/{id}/cancel | human or protocol prerequisite | web/src/routes/applications.migrate.tsx:444 |
| cancelSourceBuild | POST /builds/{id}/runs/{run}/cancel | generic scoped invocation | web/src/components/build-run.tsx:498 |
| checkApplicationSecurity | POST /applications/{id}/security/check | generic scoped invocation | web/src/lib/security.ts:50 |
| checkSecretRequirements | POST /deployment-secret-requirements | generic scoped invocation | web/src/components/deployment-secrets.tsx:74 |
| closeHostTerminal | DELETE /nodes/{node}/terminal/{session} | dedicated workflow | No literal typed call |
| closeMCPSession | DELETE /mcp | human or protocol prerequisite | No literal typed call |
| completeGitHubAppInstallation | POST /git/github/install/complete | human or protocol prerequisite | web/src/components/git-app-setup.tsx:233 |
| completeGitHubAppManifest | POST /git/github/complete | human or protocol prerequisite | web/src/components/git-app-setup.tsx:244 |
| completeGitSourceOAuth | POST /git/oauth/complete | human or protocol prerequisite | web/src/components/git-oauth.tsx:107 |
| completeNamedGitSourceOAuth | POST /git/connections/{id}/oauth/complete | human or protocol prerequisite | No literal typed call |
| completeOnboarding | POST /auth/onboarding | human or protocol prerequisite | No literal typed call |
| completeProviderMFA | POST /auth/mfa/complete | human or protocol prerequisite | No literal typed call |
| configureGitHub | PUT /integrations/github | separate installation invocation | No literal typed call |
| configureGitLab | PUT /integrations/gitlab | separate installation invocation | No literal typed call |
| confirmInstallationAccess | POST /installation/access/confirm | human or protocol prerequisite | web/src/lib/access-policy.ts:50 |
| confirmTOTP | POST /auth/mfa/totp/confirm | human or protocol prerequisite | web/src/components/account-settings.tsx:635 |
| connectLoginProvider | POST /auth/oauth/{provider}/connect | human or protocol prerequisite | web/src/components/account-settings.tsx:681 |
| connectModel | POST /models/{id}/connect | generic scoped invocation | web/src/components/model-connect.tsx:150 |
| connectSlack | POST /integrations/slack/connect | human or protocol prerequisite | web/src/components/slack-settings.tsx:830<br>web/src/components/slack-settings.tsx:832 |
| convertCompose | POST /compose/convert | generic scoped invocation | web/src/components/compose-import.tsx:185 |
| cordonNode | POST /nodes/{name}/cordon | separate installation invocation | web/src/components/node-controls.tsx:176 |
| createAgentPolicy | POST /agent-policies | human or protocol prerequisite | web/src/lib/agent-policies.ts:83 |
| createApplicationDNSRecords | POST /applications/{id}/domains/dns-records | generic scoped invocation | web/src/routes/applications.$applicationId.domains.tsx:123 |
| createApplicationTLSIssuer | POST /applications/{id}/tls/issuers | generic scoped invocation | web/src/components/tls-settings.tsx:660 |
| createBackup | POST /backups | generic scoped invocation | web/src/components/backup-run-form.tsx:63 |
| createBackupDestination | POST /backup-destinations | generic scoped invocation | web/src/components/backup-destination-form.tsx:118 |
| createBackupSchedule | POST /backup-schedules | generic scoped invocation | web/src/components/backup-schedule-form.tsx:111 |
| createCustomHostname | POST /applications/{id}/services/{service}/custom-hostnames | generic scoped invocation | No literal typed call |
| createCustomRole | POST /roles | separate installation invocation | web/src/components/pro-access.tsx:193 |
| createDeployment | POST /deployments | dedicated workflow | web/src/components/backend-certificate-form.tsx:124<br>web/src/components/delete-service-dialog.tsx:72<br>web/src/components/service-environment-form.tsx:148<br>web/src/components/deploy-dialog.tsx:446<br>web/src/components/virtual-network-connect.tsx:181<br>web/src/components/managed-actions-form.tsx:549<br>web/src/routes/applications.$applicationId.domains.tsx:666 |
| createDeploymentNotification | POST /applications/{id}/notifications | dedicated workflow | web/src/routes/applications.$applicationId.notifications.tsx:163 |
| createEnvironment | POST /projects/{project}/environments | separate installation invocation | web/src/components/project-environment.tsx:58 |
| createGitConnection | POST /git/connections | generic scoped invocation | web/src/components/git-connections.tsx:437 |
| createInstallationVPNPeer | POST /installation/access/vpn-peers | human or protocol prerequisite | web/src/components/vpn-settings.tsx:1082 |
| createJobInvocation | POST /applications/{id}/services/{service}/invocations | dedicated workflow | No literal typed call |
| createKey | POST /keys | separate installation invocation | web/src/routes/settings.tsx:614 |
| createManagedDatabase | POST /databases | generic scoped invocation | web/src/components/database-form.tsx:154<br>web/src/components/database-create.tsx:196 |
| createModelKey | POST /models/{id}/keys | generic scoped invocation | web/src/components/model-keys.tsx:162 |
| createNodeEnrollment | POST /nodes/enrollments | separate installation invocation | web/src/components/node-controls.tsx:378 |
| createPlatformMigration | POST /migrations | human or protocol prerequisite | web/src/routes/applications.migrate.tsx:153 |
| createPreview | POST /applications/{id}/previews | generic scoped invocation | web/src/routes/applications.$applicationId.previews.new.tsx:125 |
| createProject | POST /projects | separate installation invocation | web/src/components/project-wizard.tsx:110 |
| createProjectInvite | POST /projects/{project}/invites | separate installation invocation | web/src/components/team-settings.tsx:852 |
| createRegistry | POST /registries | generic scoped invocation | web/src/components/registry-settings.tsx:262 |
| createSandboxSession | POST /applications/{id}/services/{service}/sessions | dedicated workflow | No literal typed call |
| createSiteCheck | POST /site-checks | generic scoped invocation | web/src/components/site-check-form.tsx:198 |
| createSourceBuild | POST /builds | generic scoped invocation | web/src/components/build-form.tsx:446 |
| createStatusPage | POST /status-pages | generic scoped invocation | web/src/components/status-page-form.tsx:142 |
| createTLSIssuer | POST /tls/issuers | separate installation invocation | web/src/components/tls-settings.tsx:664 |
| createTeam | POST /teams | separate installation invocation | web/src/components/team-settings.tsx:586 |
| createTeamInvite | POST /teams/{id}/invites | separate installation invocation | web/src/components/team-settings.tsx:846 |
| createTerminal | POST /applications/{id}/services/{service}/terminal | dedicated workflow | web/src/components/pod-terminal.tsx:202 |
| createVirtualNetwork | POST /virtual-networks | generic scoped invocation | web/src/components/virtual-network-form.tsx:212 |
| createWorkloadSecret | POST /secrets/{name} | generic scoped invocation | web/src/components/template-secret-field.tsx:85<br>web/src/components/deployment-secrets.tsx:87<br>web/src/lib/database-binding.ts:88 |
| deleteAgentPolicy | DELETE /agent-policies/{id} | human or protocol prerequisite | web/src/lib/agent-policies.ts:110 |
| deleteBackupArtifact | DELETE /backup-artifacts/{id} | generic scoped invocation | web/src/routes/backups.tsx:454 |
| deleteBackupDestination | DELETE /backup-destinations/{id} | generic scoped invocation | web/src/routes/backups.tsx:851 |
| deleteBackupSchedule | DELETE /backup-schedules/{id} | generic scoped invocation | web/src/routes/backups.tsx:858 |
| deleteCustomHostname | DELETE /applications/{id}/services/{service}/custom-hostnames/{hostname} | generic scoped invocation | No literal typed call |
| deleteCustomRole | DELETE /roles/{role} | separate installation invocation | web/src/components/pro-access.tsx:122 |
| deleteDNSProvider | DELETE /dns-providers/{name} | separate installation invocation | web/src/routes/settings.dns-providers.tsx:182 |
| deleteDeploymentNotification | DELETE /applications/{id}/notifications/{target} | dedicated workflow | web/src/routes/applications.$applicationId.notifications.tsx:202 |
| deleteEmptyApplication | DELETE /applications/{id} | generic scoped invocation | web/src/components/delete-resource.tsx:64 |
| deleteEmptyEnvironment | DELETE /projects/{project}/environments/{environment} | separate installation invocation | web/src/components/project-settings.tsx:165 |
| deleteEmptyProject | DELETE /projects/{id} | separate installation invocation | web/src/components/delete-resource.tsx:75 |
| deleteExternalDatabase | DELETE /external-databases/{id} | generic scoped invocation | web/src/routes/databases.external.$externalDatabaseId.tsx:164 |
| deleteGitConnection | DELETE /git/connections/{id} | generic scoped invocation | web/src/components/git-connections.tsx:802 |
| deleteHuggingFaceToken | DELETE /models/hugging-face/token | generic scoped invocation | web/src/components/model-hugging-face.tsx:471 |
| deleteManagedDatabase | DELETE /databases/{id} | generic scoped invocation | web/src/components/database-workspace.tsx:495 |
| deleteModel | DELETE /models/{id} | generic scoped invocation | web/src/components/model-delete.tsx:59 |
| deleteModelKey | DELETE /models/{id}/keys/{key_id} | generic scoped invocation | web/src/components/model-keys.tsx:305 |
| deletePasskey | DELETE /auth/passkeys/{id} | human or protocol prerequisite | web/src/components/account-settings.tsx:649 |
| deletePreview | DELETE /previews/{preview} | generic scoped invocation | web/src/components/application-previews.tsx:181 |
| deletePrivateEgressBinding | DELETE /admin/private-egress-bindings/{name} | separate installation invocation | web/src/components/private-destinations.tsx:246 |
| deleteRegistry | DELETE /registries/{name} | generic scoped invocation | web/src/components/registry-settings.tsx:184 |
| deleteRetainedApplicationData | DELETE /storage/retained/{id} | generic scoped invocation | web/src/components/retained-storage.tsx:48 |
| deleteSandboxSession | DELETE /applications/{id}/services/{service}/sessions/{session} | dedicated workflow | No literal typed call |
| deleteSecretProvider | DELETE /secret-providers/{name} | separate installation invocation | web/src/components/secret-providers.tsx:156 |
| deleteSiteCheck | DELETE /site-checks/{id} | generic scoped invocation | web/src/components/site-check-detail.tsx:267 |
| deleteStatusPage | DELETE /status-pages/{id} | generic scoped invocation | web/src/components/status-page-form.tsx:497 |
| deleteTeam | DELETE /teams/{id} | separate installation invocation | web/src/components/team-settings.tsx:546 |
| deleteTerminal | DELETE /applications/{id}/services/{service}/terminal/{session} | dedicated workflow | No literal typed call |
| deleteVirtualNetwork | DELETE /virtual-networks/{name} | generic scoped invocation | web/src/routes/networks.$networkName.tsx:403 |
| deleteWorkloadSecret | DELETE /secrets/{name} | generic scoped invocation | web/src/components/application-secrets.tsx:179 |
| denyAgentApproval | POST /agent-approvals/{id}/deny | human or protocol prerequisite | No literal typed call |
| deployApplicationDraft | POST /applications/{id}/draft/deploy | generic scoped invocation | web/src/components/draft-review.tsx:68 |
| deployModel | POST /models | generic scoped invocation | web/src/components/model-deploy.tsx:156 |
| deployModelChange | POST /models/{id}/deploy | generic scoped invocation | web/src/components/model-change.tsx:89 |
| deployModelGateway | POST /model-gateway/deploy | separate installation invocation | web/src/components/model-gateway.tsx:88 |
| deploySource | POST /applications/{id}/source/deploy | dedicated workflow | web/src/components/application-source.tsx:232 |
| deploySourceBuild | POST /builds/{id}/runs/{run}/deploy | dedicated workflow | web/src/components/build-run.tsx:446 |
| deploySourceImport | POST /sources/deploy | dedicated workflow | web/src/routes/applications.import.tsx:78 |
| deployTemplate | POST /templates/{id}/deploy | dedicated workflow | web/src/components/template-form.tsx:192 |
| deploymentNotifications | GET /applications/{id}/notifications | dedicated workflow | web/src/routes/applications.$applicationId.notifications.tsx:64 |
| detectBuildFramework | POST /builds/detect | generic scoped invocation | web/src/components/build-form.tsx:212 |
| disableTOTP | POST /auth/mfa/totp/disable | human or protocol prerequisite | web/src/components/account-settings.tsx:644 |
| disallowGitRepository | DELETE /settings/git-access/repositories/{id} | separate installation invocation | web/src/components/git-access.tsx:277 |
| discardApplicationDraft | DELETE /applications/{id}/draft | generic scoped invocation | web/src/components/draft-review.tsx:95 |
| discardDomainVerification | DELETE /applications/{id}/domains/{hostname} | generic scoped invocation | web/src/routes/applications.$applicationId.domains.tsx:531 |
| disconnectSlack | DELETE /integrations/slack | separate installation invocation | web/src/components/slack-settings.tsx:414 |
| discoverPrivateEgress | POST /admin/private-egress-bindings/discover | separate installation invocation | web/src/components/private-destinations.tsx:322 |
| drainNode | POST /nodes/{name}/drain | separate installation invocation | web/src/components/node-controls.tsx:170 |
| executePodCommand | POST /applications/{id}/services/{service}/exec | dedicated workflow | No literal typed call |
| executeServerCleanup | POST /installation/cleanup/execute | human or protocol prerequisite | No literal typed call |
| exportUserAuditHistory | GET /audit/export | dedicated workflow | No literal typed call |
| finishPasskeyLogin | POST /auth/passkeys/login/finish | human or protocol prerequisite | web/src/components/auth-screen.tsx:224 |
| finishPasskeyRegistration | POST /auth/passkeys/register/finish | human or protocol prerequisite | web/src/components/account-settings.tsx:664 |
| finishPasskeyVerification | POST /auth/passkeys/verify/finish | human or protocol prerequisite | web/src/components/account-settings.tsx:524 |
| finishProviderLogin | GET /auth/oauth/{provider}/callback | human or protocol prerequisite | No literal typed call |
| finishServiceMove | POST /applications/{id}/service-moves/{move}/finish | generic scoped invocation | web/src/components/move-service-dialog.tsx:427 |
| getAccountSecurity | GET /auth/security | human or protocol prerequisite | web/src/components/account-settings.tsx:64 |
| getActionsCapacity | GET /settings/actions-capacity | separate installation invocation | web/src/components/actions-capacity-settings.tsx:134<br>web/src/components/managed-actions-form.tsx:180 |
| getActionsJobLogs | GET /applications/{id}/actions/{service}/jobs/{slot}/logs | generic scoped invocation | web/src/components/managed-actions-workflows.tsx:354 |
| getActionsProviderHold | GET /applications/{id}/actions/{service}/hold | generic scoped invocation | web/src/components/managed-actions-hold.tsx:145 |
| getAgentApproval | GET /agent-approvals/{id} | dedicated workflow | No literal typed call |
| getAgentPolicy | GET /agent-policies/{id} | human or protocol prerequisite | web/src/lib/agent-policies.ts:68 |
| getAlarmSettings | GET /alarm-settings | generic scoped invocation | web/src/lib/alarms.ts:44 |
| getAppLogSettings | GET /settings/app-logs | separate installation invocation | web/src/components/app-log-settings.tsx:19<br>web/src/components/app-log-settings.tsx:89 |
| getAppearance | GET /settings/appearance | separate installation invocation | No literal typed call |
| getApplication | GET /applications/{id} | generic scoped invocation | web/src/components/backend-certificate-form.tsx:79<br>web/src/components/shell.tsx:240<br>web/src/components/model-connect.tsx:135<br>web/src/components/build-form.tsx:114<br>web/src/components/service-environment-form.tsx:72<br>web/src/components/move-service-dialog.tsx:63<br>web/src/components/virtual-network-connect.tsx:96<br>web/src/components/virtual-network-connect.tsx:123<br>web/src/routes/templates.$templateId.tsx:19<br>web/src/routes/applications.$applicationId.previews.new.tsx:27<br>web/src/routes/applications.$applicationId.previews.new.tsx:238<br>web/src/routes/databases.$databaseId.connect.tsx:75<br>web/src/routes/deployments.$deploymentId.tsx:58<br>web/src/routes/databases.$databaseId.provision-application.tsx:50<br>web/src/routes/applications.$applicationId.services.new.tsx:31<br>web/src/routes/applications.$applicationId.source.tsx:19<br>web/src/routes/applications.$applicationId.configure.tsx:32<br>web/src/routes/applications.$applicationId.tsx:188<br>web/src/routes/builds.new.tsx:23<br>web/src/routes/applications.$applicationId.notifications.tsx:57<br>web/src/routes/applications.$applicationId.domains.tsx:41<br>web/src/routes/applications.$applicationId.domains.tsx:147<br>web/src/routes/applications.$applicationId.environment.tsx:22<br>web/src/routes/databases.$databaseId.migration-lock-recovery.tsx:55<br>web/src/routes/applications.$applicationId.certificates.tsx:21 |
| getApplicationActionsSpending | GET /applications/{id}/actions/spending | generic scoped invocation | web/src/components/application-spending.tsx:61 |
| getApplicationDraft | GET /applications/{id}/draft | generic scoped invocation | web/src/lib/drafts.ts:14 |
| getApplicationManifests | GET /applications/{id}/manifests | generic scoped invocation | No literal typed call |
| getApplicationSecurity | GET /applications/{id}/security | generic scoped invocation | web/src/lib/security.ts:44 |
| getAuthStatus | GET /auth/status | human or protocol prerequisite | web/src/components/team-settings.tsx:816<br>web/src/components/auth-screen.tsx:89<br>web/src/lib/installation-settings.ts:22 |
| getBackup | GET /backups/{id} | generic scoped invocation | web/src/routes/backups.$jobId.tsx:31 |
| getBackupArtifact | GET /backup-artifacts/{id} | generic scoped invocation | web/src/routes/databases.import.tsx:62<br>web/src/routes/backups.artifacts.$artifactId.restore.tsx:41 |
| getCloudCapabilities | GET /cloud/capabilities | generic scoped invocation | No literal typed call |
| getCustomHostname | GET /applications/{id}/services/{service}/custom-hostnames/{hostname} | generic scoped invocation | No literal typed call |
| getCustomHostnameSettings | GET /settings/custom-hostnames | separate installation invocation | No literal typed call |
| getDatabaseApplicationProvisioningOperation | GET /database-application-provisioning-operations/{id} | generic scoped invocation | No literal typed call |
| getDatabaseFailureHistory | GET /databases/{id}/failures | generic scoped invocation | web/src/components/database-workspace.tsx:79 |
| getDatabaseImport | GET /backup-imports/{id} | generic scoped invocation | web/src/routes/databases.import.tsx:53 |
| getDatabaseMetricHistory | GET /databases/{id}/metrics | generic scoped invocation | web/src/components/database-cockpit.tsx:33 |
| getDatabaseMigrationLockRecoveryOperation | GET /database-migration-lock-recovery-operations/{id} | generic scoped invocation | No literal typed call |
| getDatabaseOperation | GET /database-operations/{id} | generic scoped invocation | web/src/routes/databases.$databaseId.resize-retry.tsx:31<br>web/src/routes/databases.$databaseId.switchover.tsx:34 |
| getDatabasePrivateAccessGuide | POST /databases/{id}/private-access | generic scoped invocation | web/src/routes/databases.$databaseId.private-access.tsx:57 |
| getDatabasePublicEndpointCapabilities | GET /databases/{id}/public-endpoint-capabilities | generic scoped invocation | web/src/lib/databases.ts:55 |
| getDatabasePublicEndpointOperation | GET /database-public-endpoint-operations/{id} | generic scoped invocation | web/src/routes/databases.$databaseId.public-endpoints.tsx:92 |
| getDatabasePublicTrust | GET /databases/{id}/trust | generic scoped invocation | web/src/components/database-security.tsx:77 |
| getDatabaseQueryCapabilities | GET /databases/{id}/query-capabilities | generic scoped invocation | web/src/lib/databases.ts:22 |
| getDeployment | GET /deployments/{id} | dedicated workflow | web/src/components/shell.tsx:208<br>web/src/components/application-workspace.tsx:70<br>web/src/components/application-workspace.tsx:270<br>web/src/components/parent-navigation.tsx:28<br>web/src/components/build-run.tsx:120<br>web/src/routes/deployments.$deploymentId.tsx:45<br>web/src/routes/deployments.$deploymentId.tsx:73 |
| getDeviceConsent | GET /auth/device | human or protocol prerequisite | web/src/routes/login.device.tsx:29<br>web/src/routes/login.authorize.tsx:75 |
| getExternalDatabase | GET /external-databases/{id} | generic scoped invocation | web/src/lib/external-databases.ts:20 |
| getExternalDatabaseOperation | GET /external-database-operations/{id} | generic scoped invocation | No literal typed call |
| getExternalDatabaseTrust | GET /external-databases/{id}/trust | generic scoped invocation | No literal typed call |
| getGitAccess | GET /settings/git-access | separate installation invocation | web/src/components/git-access.tsx:31 |
| getGitConnection | GET /git/connections/{id} | generic scoped invocation | web/src/components/git-connections.tsx:154 |
| getGitProviderSetup | GET /git/setup | generic scoped invocation | web/src/lib/git-connections.ts:72 |
| getHostAccess | GET /host-access | separate installation invocation | web/src/routes/settings.host-access.tsx:28<br>web/src/routes/infrastructure.nodes.$node.terminal.tsx:14 |
| getHuggingFaceModel | GET /models/hugging-face | generic scoped invocation | web/src/lib/models.ts:120 |
| getHuggingFaceToken | GET /models/hugging-face/token | generic scoped invocation | web/src/lib/models.ts:138 |
| getIdempotentDeployment | GET /idempotency/{key} | dedicated workflow | No literal typed call |
| getIdentity | GET /me | separate installation invocation | web/src/components/shell.tsx:69 |
| getInstallationAccess | GET /installation/access | separate installation invocation | web/src/lib/access-policy.ts:20 |
| getInstallationLoginProvider | GET /installation/login-providers/{provider} | separate installation invocation | web/src/components/login-provider-settings.tsx:40 |
| getInstallationLogs | GET /installation/logs | separate installation invocation | No literal typed call |
| getInstallationSMTP | GET /installation/smtp | separate installation invocation | web/src/components/smtp-settings.tsx:32 |
| getInstallationSetup | GET /installation/setup | separate installation invocation | web/src/components/installation.tsx:42 |
| getInstallationStatus | GET /installation/status | separate installation invocation | web/src/components/installation.tsx:149<br>web/src/components/installation.tsx:297 |
| getJobInvocation | GET /applications/{id}/services/{service}/invocations/{invocation} | dedicated workflow | No literal typed call |
| getJobInvocationLogs | GET /applications/{id}/services/{service}/invocations/{invocation}/logs | dedicated workflow | No literal typed call |
| getKubernetesPatchSettings | GET /settings/kubernetes-patches | separate installation invocation | web/src/components/kubernetes-patch-settings.tsx:19<br>web/src/components/kubernetes-patch-settings.tsx:58 |
| getLicenseStatus | GET /license | separate installation invocation | web/src/lib/license.ts:6 |
| getManagedActions | GET /applications/{id}/actions | generic scoped invocation | web/src/components/service-detail.tsx:1352<br>web/src/components/managed-actions-workflows.tsx:93<br>web/src/components/managed-actions-status.tsx:22 |
| getManagedActionsCapabilities | GET /actions/capabilities | generic scoped invocation | web/src/components/managed-actions-form.tsx:166 |
| getManagedDatabase | GET /databases/{id} | generic scoped invocation | web/src/lib/databases.ts:86 |
| getManagedPlatform | GET /managed-platforms/{id} | generic scoped invocation | web/src/lib/managed-platforms.ts:61 |
| getManagedPlatformCatalog | GET /managed-platforms/catalog | generic scoped invocation | web/src/lib/managed-platforms.ts:47 |
| getManagedPlatformOperation | GET /managed-platform-operations/{id} | generic scoped invocation | No literal typed call |
| getManagedPlatformPublicTrust | GET /managed-platforms/{id}/trust | generic scoped invocation | web/src/components/platform-security.tsx:31 |
| getManagedPlatformRecoveryOperation | GET /managed-platform-recovery-operations/{id} | generic scoped invocation | No literal typed call |
| getModel | GET /models/{id} | generic scoped invocation | web/src/lib/models.ts:70 |
| getModelGateway | GET /model-gateway | generic scoped invocation | web/src/lib/models.ts:97 |
| getOnboarding | GET /auth/onboarding | human or protocol prerequisite | web/src/routes/login.onboarding.tsx:16 |
| getOrganizationSecurity | GET /organization/security | separate installation invocation | web/src/components/pro-access.tsx:286 |
| getPlatformMigration | GET /migrations/{id} | generic scoped invocation | web/src/routes/applications.migrate.tsx:404 |
| getPreview | GET /previews/{preview} | generic scoped invocation | No literal typed call |
| getPrivateEgressBinding | GET /admin/private-egress-bindings/{name} | separate installation invocation | No literal typed call |
| getProfile | GET /auth/profile | human or protocol prerequisite | web/src/routes/settings.profile.tsx:17 |
| getProxy | GET /settings/haproxy | separate installation invocation | web/src/components/proxy-settings.tsx:38<br>web/src/components/proxy-settings.tsx:251 |
| getPublicStatusPage | GET /public/status-pages/{slug} | human or protocol prerequisite | No literal typed call |
| getSandboxSession | GET /applications/{id}/services/{service}/sessions/{session} | dedicated workflow | No literal typed call |
| getSecretProvider | GET /secret-providers/{name} | separate installation invocation | web/src/components/secret-provider-form.tsx:121<br>web/src/components/secret-provider-editor.tsx:15 |
| getSecurityOverview | GET /security/advisories | generic scoped invocation | web/src/lib/security.ts:33 |
| getSecuritySettings | GET /security/settings | separate installation invocation | web/src/lib/security.ts:71 |
| getServerCleanupOperation | GET /installation/cleanup/operations/{id} | human or protocol prerequisite | No literal typed call |
| getServiceDelivery | GET /applications/{id}/services/{service}/delivery | generic scoped invocation | web/src/components/service-delivery.tsx:23 |
| getServiceRuntime | GET /applications/{id}/services/{service}/runtime | generic scoped invocation | web/src/components/pod-terminal.tsx:65<br>web/src/components/service-inspector.tsx:25<br>web/src/components/service-detail.tsx:70<br>web/src/components/logs.tsx:109<br>web/src/routes/applications.$applicationId.tsx:214 |
| getServiceTLS | GET /applications/{id}/services/{service}/tls | generic scoped invocation | web/src/components/tls-settings.tsx:60 |
| getShowcase | GET /showcase | generic scoped invocation | web/src/components/sample-banner.tsx:19 |
| getSiteCheck | GET /site-checks/{id} | generic scoped invocation | web/src/components/site-check-form.tsx:208<br>web/src/lib/site-checks.ts:49 |
| getSlackIntegration | GET /integrations/slack | separate installation invocation | web/src/components/slack-settings.tsx:71<br>web/src/components/slack-settings.tsx:922 |
| getSource | GET /applications/{id}/source | generic scoped invocation | web/src/components/application-source.tsx:36<br>web/src/routes/applications.$applicationId.source.tsx:26 |
| getSourceBuild | GET /builds/{id} | generic scoped invocation | web/src/components/shell.tsx:229<br>web/src/routes/builds.$buildId.edit.tsx:17<br>web/src/routes/builds.$buildId.tsx:63 |
| getStatusPage | GET /status-pages/{id} | generic scoped invocation | web/src/components/status-page-form.tsx:151<br>web/src/lib/site-checks.ts:67 |
| getVirtualNetwork | GET /virtual-networks/{name} | generic scoped invocation | web/src/components/virtual-network-connect.tsx:129<br>web/src/components/virtual-network-form.tsx:124<br>web/src/routes/networks.$networkName.tsx:66<br>web/src/routes/networks.$networkName.tsx:360<br>web/src/routes/networks.$networkName.connect.tsx:28 |
| gitHubAppWebhook | POST /webhooks/github-app/{app} | human or protocol prerequisite | No literal typed call |
| githubStatus | GET /integrations/github | separate installation invocation | No literal typed call |
| githubWebhook | POST /webhooks/github | human or protocol prerequisite | No literal typed call |
| gitlabStatus | GET /integrations/gitlab | separate installation invocation | No literal typed call |
| gitlabWebhook | POST /webhooks/gitlab | human or protocol prerequisite | No literal typed call |
| grantHostAccess | PUT /host-access/{user} | separate installation invocation | web/src/routes/settings.host-access.tsx:80 |
| heartbeatSandboxSession | POST /applications/{id}/services/{service}/sessions/{session}/heartbeat | dedicated workflow | No literal typed call |
| inspectInvite | POST /auth/invites/inspect | human or protocol prerequisite | web/src/components/auth-screen.tsx:109 |
| inspectServiceBinding | GET /applications/{id}/services/{service}/bindings/{variable} | generic scoped invocation | web/src/components/binding-connection-test.tsx:64 |
| installBuildWorkflow | POST /builds/{id}/install | generic scoped invocation | web/src/routes/builds.$buildId.tsx:415 |
| listActionsJobs | GET /applications/{id}/actions/{service}/jobs | generic scoped invocation | web/src/components/managed-actions-workflows.tsx:80 |
| listAgentApprovals | GET /agent-approvals | human or protocol prerequisite | web/src/lib/agent-policies.ts:132 |
| listAgentPolicies | GET /agent-policies | human or protocol prerequisite | web/src/lib/agent-policies.ts:59 |
| listAgentPolicyVersions | GET /agent-policies/{id}/versions | human or protocol prerequisite | web/src/lib/agent-policies.ts:77 |
| listAlarms | GET /alarms | generic scoped invocation | web/src/lib/alarms.ts:27 |
| listApplicationDNSProviders | GET /applications/{id}/domains/dns-providers | generic scoped invocation | web/src/routes/applications.$applicationId.domains.tsx:59 |
| listApplicationDomains | GET /applications/{id}/domains | generic scoped invocation | web/src/routes/applications.$applicationId.tsx:198<br>web/src/routes/applications.$applicationId.domains.tsx:48 |
| listApplicationLogSources | GET /applications/{id}/log-sources | generic scoped invocation | web/src/components/logs.tsx:83 |
| listApplicationPreviews | GET /applications/{id}/previews | generic scoped invocation | web/src/components/application-previews.tsx:36 |
| listApplicationTLSIssuers | GET /applications/{id}/tls/issuers | generic scoped invocation | web/src/components/tls-settings.tsx:35 |
| listApplications | GET /applications | generic scoped invocation | web/src/components/model-connect.tsx:123<br>web/src/components/command-palette.tsx:48<br>web/src/components/move-service-dialog.tsx:44<br>web/src/components/compute-notice.tsx:14<br>web/src/components/application-list.tsx:72<br>web/src/components/virtual-network-form.tsx:68<br>web/src/routes/databases.$databaseId.connect.tsx:62<br>web/src/routes/databases.$databaseId.provision-application.tsx:32<br>web/src/routes/databases.$databaseId.migration-lock-recovery.tsx:37 |
| listAudit | GET /audit | separate installation invocation | web/src/routes/settings.tsx:851 |
| listBackendCertificates | GET /applications/{id}/services/{service}/certificates | generic scoped invocation | web/src/components/service-delivery.tsx:31 |
| listBackupArtifacts | GET /backup-artifacts | generic scoped invocation | web/src/components/database-backups.tsx:13<br>web/src/routes/backups.tsx:173<br>web/src/routes/databases.$databaseId.recover.tsx:29<br>web/src/routes/backups.artifacts.$artifactId.restore.tsx:47 |
| listBackupDestinations | GET /backup-destinations | generic scoped invocation | web/src/lib/backups.ts:63 |
| listBackupSchedules | GET /backup-schedules | generic scoped invocation | web/src/lib/backups.ts:77 |
| listBackupTargets | GET /backup-targets | generic scoped invocation | web/src/lib/backups.ts:70 |
| listBackups | GET /backups | generic scoped invocation | web/src/routes/backups.tsx:160<br>web/src/routes/backups.tsx:683 |
| listCustomHostnames | GET /applications/{id}/services/{service}/custom-hostnames | generic scoped invocation | No literal typed call |
| listCustomRoles | GET /roles | separate installation invocation | web/src/components/pro-access.tsx:27 |
| listDNSProviders | GET /dns-providers | separate installation invocation | web/src/components/dns-provider-credential-fields.tsx:306<br>web/src/routes/settings.dns-providers.tsx:53 |
| listDatabaseConnections | GET /databases/{id}/connections | generic scoped invocation | web/src/lib/databases.ts:73 |
| listDatabaseExplorerConnections | GET /database-explorer/connections | generic scoped invocation | web/src/components/database-explorer-link.tsx:18 |
| listDatabaseOperations | GET /databases/{id}/operations | generic scoped invocation | web/src/lib/databases.ts:36 |
| listDatabasePlacementNodes | GET /database-placement/nodes | generic scoped invocation | web/src/lib/databases.ts:29 |
| listDatabasePublicEndpoints | GET /databases/{id}/public-endpoints | generic scoped invocation | web/src/lib/databases.ts:44 |
| listExternalDatabaseConnections | GET /external-databases/{id}/connections | generic scoped invocation | web/src/lib/external-databases.ts:27 |
| listExternalDatabases | GET /external-databases | generic scoped invocation | web/src/lib/external-databases.ts:13 |
| listGitConnections | GET /git/connections | generic scoped invocation | web/src/lib/git-connections.ts:18 |
| listGitRepositories | GET /git/connections/{id}/repositories | generic scoped invocation | web/src/components/git-repository-field.tsx:54 |
| listHumanSessions | GET /auth/sessions | human or protocol prerequisite | web/src/components/account-settings.tsx:70 |
| listInstallationVPNPeers | GET /installation/access/vpn-peers | human or protocol prerequisite | web/src/components/vpn-settings.tsx:205 |
| listJobInvocations | GET /applications/{id}/services/{service}/invocations | dedicated workflow | No literal typed call |
| listKeys | GET /keys | separate installation invocation | web/src/components/agent-policy-editor.tsx:70<br>web/src/routes/settings.tsx:300 |
| listManagedDatabases | GET /databases | generic scoped invocation | web/src/lib/databases.ts:96 |
| listManagedPlatformOperations | GET /managed-platforms/{id}/operations | generic scoped invocation | web/src/lib/managed-platforms.ts:72 |
| listManagedPlatformRecoveryOperations | GET /managed-platforms/{id}/recovery-operations | generic scoped invocation | web/src/lib/managed-platforms.ts:84 |
| listManagedPlatforms | GET /managed-platforms | generic scoped invocation | web/src/lib/managed-platforms.ts:32 |
| listMigrationSourceProjects | POST /migrations/projects | human or protocol prerequisite | web/src/routes/applications.migrate.tsx:141 |
| listModelCatalog | GET /models/catalog | generic scoped invocation | web/src/lib/models.ts:50 |
| listModelConnections | GET /models/{id}/connections | generic scoped invocation | web/src/lib/models.ts:81 |
| listModelKeys | GET /models/{id}/keys | generic scoped invocation | web/src/lib/models.ts:90 |
| listModels | GET /models | generic scoped invocation | web/src/lib/models.ts:60 |
| listNodeEnrollments | GET /nodes/enrollments | separate installation invocation | web/src/components/node-controls.tsx:216 |
| listNodes | GET /nodes | separate installation invocation | web/src/components/node-controls.tsx:142<br>web/src/routes/infrastructure.tsx:224 |
| listPlacementNodes | GET /placement/nodes | generic scoped invocation | web/src/components/service-execution-fields.tsx:76<br>web/src/components/managed-actions-form.tsx:224<br>web/src/components/model-deploy.tsx:184<br>web/src/routes/applications.$applicationId.services.new.tsx:39 |
| listPlatformMigrations | GET /migrations | generic scoped invocation | web/src/routes/applications.migrate.tsx:360 |
| listPrivateEgressBindings | GET /admin/private-egress-bindings | separate installation invocation | web/src/components/private-destinations.tsx:44 |
| listProjectGitConnections | GET /git/project-connections | generic scoped invocation | web/src/lib/git-connections.ts:54 |
| listProjectMembers | GET /projects/{project}/members | separate installation invocation | web/src/components/team-settings.tsx:102 |
| listProjects | GET /projects | separate installation invocation | web/src/components/team-settings.tsx:85<br>web/src/lib/projects.ts:8 |
| listRegistries | GET /registries | generic scoped invocation | web/src/components/build-form.tsx:156<br>web/src/components/deploy-dialog.tsx:134<br>web/src/components/registry-settings.tsx:28<br>web/src/components/registry-editor-page.tsx:14 |
| listRequests | GET /requests | generic scoped invocation | web/src/components/requests.tsx:74 |
| listRetainedApplicationData | GET /storage/retained | generic scoped invocation | web/src/components/retained-storage.tsx:36 |
| listSandboxSessions | GET /applications/{id}/services/{service}/sessions | dedicated workflow | No literal typed call |
| listScopedPrivateEgressBindings | GET /private-egress-bindings | generic scoped invocation | No literal typed call |
| listSecretProviders | GET /secret-providers | separate installation invocation | web/src/components/secret-providers.tsx:22 |
| listServiceMoves | GET /applications/{id}/service-moves | generic scoped invocation | web/src/components/move-service-dialog.tsx:298 |
| listSiteChecks | GET /site-checks | generic scoped invocation | web/src/lib/site-checks.ts:40 |
| listSlackChannels | GET /integrations/slack/channels | separate installation invocation | web/src/components/slack-settings.tsx:712<br>web/src/components/slack-settings.tsx:738 |
| listSlackDeliveries | GET /integrations/slack/deliveries | separate installation invocation | web/src/components/slack-settings.tsx:82 |
| listSourceBuildRuns | GET /builds/{id}/runs | generic scoped invocation | web/src/routes/builds.$buildId.tsx:69 |
| listSourceBuilds | GET /builds | generic scoped invocation | web/src/components/build-summary.tsx:157<br>web/src/routes/builds.tsx:44 |
| listStatusPages | GET /status-pages | generic scoped invocation | web/src/lib/site-checks.ts:58 |
| listTLSIssuers | GET /tls/issuers | separate installation invocation | web/src/components/tls-settings.tsx:33 |
| listTeamMembers | GET /teams/{id}/members | separate installation invocation | web/src/components/team-settings.tsx:94 |
| listTeams | GET /teams | separate installation invocation | web/src/components/agent-policy-editor.tsx:65<br>web/src/components/team-settings.tsx:64 |
| listTemplates | GET /templates | generic scoped invocation | web/src/routes/templates.tsx:42<br>web/src/routes/templates.$templateId.tsx:28 |
| listUserAuditHistory | GET /audit/history | separate installation invocation | web/src/components/audit-history.tsx:31 |
| listUsers | GET /users | separate installation invocation | web/src/components/agent-policy-editor.tsx:75<br>web/src/components/audit-history.tsx:24<br>web/src/components/team-settings.tsx:965<br>web/src/routes/settings.tsx:857<br>web/src/routes/settings.host-access.tsx:33 |
| listVirtualNetworkCandidates | GET /virtual-networks/{name}/candidates | generic scoped invocation | web/src/components/virtual-network-connect.tsx:74 |
| listVirtualNetworks | GET /virtual-networks | generic scoped invocation | web/src/routes/networks.tsx:34<br>web/src/routes/networks.new.tsx:18 |
| listVolumeResizes | GET /applications/{id}/volume-resizes | generic scoped invocation | web/src/components/volume-resize.tsx:47 |
| listWorkloadSecrets | GET /secrets | generic scoped invocation | web/src/components/service-secrets.tsx:35<br>web/src/components/application-secrets.tsx:34<br>web/src/components/template-form.tsx:99<br>web/src/routes/databases.$databaseId.connect.tsx:92 |
| loginWithPassword | POST /auth/login | human or protocol prerequisite | No literal typed call |
| logoutHuman | POST /auth/logout | human or protocol prerequisite | No literal typed call |
| mcpMessage | POST /mcp | human or protocol prerequisite | No literal typed call |
| namedGitWebhook | POST /webhooks/git/{connection} | human or protocol prerequisite | No literal typed call |
| observeSourceBuild | GET /builds/{id}/runs/{run} | generic scoped invocation | web/src/components/build-run.tsx:107 |
| openHostTerminal | POST /nodes/{node}/terminal | dedicated workflow | web/src/components/pod-terminal.tsx:193 |
| planApplicationDraft | POST /applications/{id}/draft/plan | generic scoped invocation | web/src/components/draft-review.tsx:48 |
| planBackupRestore | POST /backup-artifacts/{id}/restore-plan | generic scoped invocation | web/src/routes/backups.artifacts.$artifactId.restore.tsx:362 |
| planDatabaseCapacity | POST /database-capacity-plan | generic scoped invocation | web/src/components/database-form.tsx:124<br>web/src/components/database-create.tsx:123 |
| planDeployment | POST /plan | dedicated workflow | web/src/components/backend-certificate-form.tsx:96<br>web/src/components/delete-service-dialog.tsx:57<br>web/src/components/service-environment-form.tsx:113<br>web/src/components/deploy-dialog.tsx:331<br>web/src/components/deploy-dialog.tsx:380<br>web/src/components/virtual-network-connect.tsx:151<br>web/src/components/managed-actions-form.tsx:513<br>web/src/routes/applications.$applicationId.domains.tsx:154 |
| planModel | POST /models/plan | generic scoped invocation | web/src/components/model-deploy.tsx:153 |
| planModelChange | POST /models/{id}/plan | generic scoped invocation | web/src/components/model-change.tsx:82 |
| planModelConnection | POST /models/{id}/connection-plan | generic scoped invocation | web/src/components/model-connect.tsx:146 |
| planModelGateway | POST /model-gateway/plan | separate installation invocation | web/src/components/model-gateway.tsx:85 |
| planServiceMove | POST /applications/{id}/services/{service}/move-plan | generic scoped invocation | web/src/components/move-service-dialog.tsx:72 |
| planSource | POST /applications/{id}/source/plan | generic scoped invocation | web/src/components/application-source.tsx:132 |
| planSourceBuildDeployment | POST /builds/{id}/runs/{run}/plan | dedicated workflow | web/src/components/build-run.tsx:149 |
| planSourceImport | POST /sources/plan | generic scoped invocation | web/src/routes/applications.import.tsx:90 |
| planTemplate | POST /templates/{id}/plan | generic scoped invocation | web/src/components/template-form.tsx:121<br>web/src/components/template-form.tsx:145 |
| planVirtualNetwork | POST /virtual-networks/plan | generic scoped invocation | web/src/components/virtual-network-form.tsx:86 |
| planVolumeResize | POST /applications/{id}/volume-resizes/plan | generic scoped invocation | web/src/components/volume-resize.tsx:199 |
| pollDeviceAuthorization | POST /auth/device/token | human or protocol prerequisite | No literal typed call |
| pollHostTerminal | GET /nodes/{node}/terminal/{session}/poll | dedicated workflow | No literal typed call |
| pollTerminal | GET /applications/{id}/services/{service}/terminal/{session}/poll | dedicated workflow | No literal typed call |
| previewAgentPolicy | POST /agent-policies/preview | human or protocol prerequisite | web/src/lib/agent-policies.ts:121 |
| previewBuildWorkflow | POST /builds/{id}/preview | generic scoped invocation | web/src/routes/builds.$buildId.tsx:82 |
| provisionDatabaseApplication | POST /databases/{id}/application-provision | generic scoped invocation | No literal typed call |
| proxyDatabaseExplorer | POST /database-explorer/http | human or protocol prerequisite | No literal typed call |
| publishAgentPolicy | POST /agent-policies/{id}/publish | human or protocol prerequisite | web/src/lib/agent-policies.ts:101 |
| publishDatabasePublicEndpoint | POST /databases/{id}/public-endpoints | generic scoped invocation | web/src/routes/databases.$databaseId.public-endpoints.tsx:244 |
| putActionsCapacity | PUT /settings/actions-capacity | separate installation invocation | web/src/components/actions-capacity-settings.tsx:169 |
| putAlarmSettings | PUT /alarm-settings | generic scoped invocation | web/src/routes/alarms.settings.tsx:155 |
| putAppLogSettings | PUT /settings/app-logs | separate installation invocation | web/src/components/app-log-settings.tsx:72 |
| putCustomHostnameSettings | PUT /settings/custom-hostnames | separate installation invocation | No literal typed call |
| putDNSProvider | PUT /dns-providers/{name} | separate installation invocation | web/src/components/dns-provider-credential-fields.tsx:360 |
| putGitAccessSettings | PUT /settings/git-access | separate installation invocation | web/src/components/git-access.tsx:72 |
| putInstallationAccess | PUT /installation/access | human or protocol prerequisite | web/src/lib/access-policy.ts:37 |
| putInstallationLoginProvider | PUT /installation/login-providers/{provider} | separate installation invocation | web/src/components/login-provider-settings.tsx:225 |
| putInstallationSMTP | PUT /installation/smtp | separate installation invocation | web/src/components/smtp-settings.tsx:197 |
| putKubernetesPatchSettings | PUT /settings/kubernetes-patches | separate installation invocation | web/src/components/kubernetes-patch-settings.tsx:50 |
| putPrivateEgressBinding | PUT /admin/private-egress-bindings/{name} | separate installation invocation | web/src/components/private-destinations.tsx:186 |
| putSecretProvider | PUT /secret-providers/{name} | separate installation invocation | web/src/components/secret-provider-form.tsx:86 |
| putSecurityPolicy | PUT /applications/{id}/security/policy | generic scoped invocation | web/src/lib/security.ts:64 |
| putSecuritySettings | PUT /security/settings | separate installation invocation | web/src/lib/security.ts:76 |
| putTemplateSecret | PUT /templates/{id}/secrets/{name} | generic scoped invocation | web/src/components/template-secret-field.tsx:90 |
| putWorkloadSecret | PUT /secrets/{name} | generic scoped invocation | web/src/components/application-secrets.tsx:224<br>web/src/lib/save-environment.ts:35 |
| queryInstallationLogs | POST /installation/logs/query | separate installation invocation | web/src/components/logs.tsx:148 |
| queryLogs | POST /applications/{id}/logs/query | generic scoped invocation | web/src/components/logs.tsx:154<br>web/src/components/logs.tsx:649 |
| queryManagedDatabase | POST /databases/{id}/query | dedicated workflow | web/src/routes/databases.$databaseId.query.tsx:117 |
| readAlarm | POST /alarms/{id}/read | generic scoped invocation | No literal typed call |
| recoverDatabaseMigrationLock | POST /databases/{id}/migration-lock-recover | generic scoped invocation | No literal typed call |
| registerAccount | POST /auth/register | human or protocol prerequisite | No literal typed call |
| releaseActionsProviderHold | POST /applications/{id}/actions/{service}/hold/release | generic scoped invocation | web/src/lib/actions-hold.ts:36 |
| removeLicense | DELETE /license | separate installation invocation | web/src/components/license-settings.tsx:229 |
| removeShowcase | POST /showcase/remove | separate installation invocation | web/src/components/sample-banner.tsx:114 |
| renameApplication | PUT /applications/{id}/name | generic scoped invocation | web/src/components/rename-resource.tsx:176 |
| renameProject | PUT /projects/{id}/name | separate installation invocation | web/src/components/rename-resource.tsx:185 |
| renameService | PUT /applications/{id}/services/{service}/name | generic scoped invocation | web/src/components/rename-resource.tsx:169 |
| replaceDatabaseConnection | POST /databases/{id}/connect | generic scoped invocation | web/src/routes/databases.$databaseId.connect.tsx:211 |
| replaceRecoveryCodes | POST /auth/mfa/recovery-codes | human or protocol prerequisite | web/src/components/account-settings.tsx:673 |
| requestPasswordReset | POST /auth/password/forgot | human or protocol prerequisite | No literal typed call |
| requestRouting | GET /applications/{id}/services/{service}/requests/routing | generic scoped invocation | web/src/components/requests.tsx:462 |
| resetPassword | POST /auth/password/reset | human or protocol prerequisite | No literal typed call |
| resetUserFactors | POST /users/{id}/mfa/reset | human or protocol prerequisite | web/src/components/team-settings.tsx:1157 |
| resizeManagedDatabase | POST /databases/{id}/resize | generic scoped invocation | web/src/components/database-clickhouse-access.tsx:70<br>web/src/components/database-form.tsx:145 |
| restartService | POST /applications/{id}/services/{service}/restart | generic scoped invocation | web/src/components/service-detail.tsx:1207 |
| restoreBackup | POST /backup-artifacts/{id}/restore | generic scoped invocation | web/src/routes/databases.$databaseId.recover.tsx:118<br>web/src/routes/backups.artifacts.$artifactId.restore.tsx:340 |
| resumeDeployment | POST /deployments/{id}/resume | generic scoped invocation | web/src/routes/deployments.$deploymentId.tsx:251 |
| resumeGitHubAppSetup | POST /git/connections/{id}/github/setup | human or protocol prerequisite | web/src/components/git-app-setup.tsx:102 |
| resumeService | POST /applications/{id}/services/{service}/resume | generic scoped invocation | No literal typed call |
| retryManagedDatabaseResize | POST /databases/{id}/resize-retry | generic scoped invocation | web/src/routes/databases.$databaseId.resize-retry.tsx:72 |
| retryModel | POST /models/{id}/retry | generic scoped invocation | web/src/components/model-detail.tsx:311 |
| retryOracleDatabaseSwitchover | POST /databases/{id}/switchover-retry | generic scoped invocation | web/src/routes/databases.$databaseId.switchover.tsx:80 |
| retryServiceVolumeCleanup | POST /deployments/{id}/volume-cleanup | generic scoped invocation | web/src/routes/deployments.$deploymentId.tsx:308 |
| revealDatabaseCredentials | POST /databases/{id}/credentials | generic scoped invocation | web/src/routes/databases.$databaseId.tsx:437 |
| reviewDatabaseApplicationProvisioning | POST /databases/{id}/application-provisioning-plan | generic scoped invocation | No literal typed call |
| reviewDatabaseConnection | POST /databases/{id}/connection-plan | generic scoped invocation | web/src/routes/databases.$databaseId.connect.tsx:194 |
| reviewDatabaseImport | POST /backup-imports | generic scoped invocation | web/src/routes/databases.import.tsx:210 |
| reviewDatabaseMigrationLockRecovery | POST /databases/{id}/migration-lock-recovery-plan | generic scoped invocation | No literal typed call |
| reviewDatabasePublicEndpoint | POST /databases/{id}/public-endpoint-plan | generic scoped invocation | web/src/routes/databases.$databaseId.public-endpoints.tsx:197 |
| reviewDatabaseResize | POST /databases/{id}/resize-plan | generic scoped invocation | web/src/components/database-clickhouse-access.tsx:56<br>web/src/components/database-form.tsx:133 |
| reviewLegacyExternalDatabaseBinding | POST /external-databases/{id}/connection-plan | generic scoped invocation | web/src/routes/databases.external.$externalDatabaseId.connect.tsx:59 |
| reviewManagedDatabaseRecovery | POST /databases/{id}/restore-plan | generic scoped invocation | web/src/routes/databases.$databaseId.recover.tsx:105<br>web/src/routes/backups.artifacts.$artifactId.restore.tsx:349 |
| reviewManagedDatabaseResizeRetry | POST /databases/{id}/resize-retry-plan | generic scoped invocation | web/src/routes/databases.$databaseId.resize-retry.tsx:66 |
| reviewManagedPlatform | POST /managed-platforms/reviews | generic scoped invocation | web/src/routes/platforms.new.tsx:334<br>web/src/routes/platforms.$platformId.delete.tsx:45 |
| reviewManagedPlatformRecovery | POST /managed-platform-recovery/reviews | generic scoped invocation | web/src/components/platform-recovery.tsx:182 |
| reviewOracleDatabaseSwitchover | POST /databases/{id}/switchover-plan | generic scoped invocation | web/src/routes/databases.$databaseId.switchover.tsx:73 |
| reviewServerCleanup | POST /installation/cleanup/review | human or protocol prerequisite | No literal typed call |
| revokeDatabasePublicEndpoint | DELETE /databases/{id}/public-endpoints/{endpoint} | generic scoped invocation | web/src/routes/databases.$databaseId.public-endpoints.tsx:281 |
| revokeHostAccess | DELETE /host-access/{user}/{node} | separate installation invocation | web/src/routes/settings.host-access.tsx:241 |
| revokeHumanSession | DELETE /auth/sessions/{id} | human or protocol prerequisite | web/src/components/account-settings.tsx:430 |
| revokeInstallationVPNPeer | DELETE /installation/access/vpn-peers/{id} | human or protocol prerequisite | web/src/components/vpn-settings.tsx:225 |
| revokeKey | DELETE /keys/{id} | separate installation invocation | web/src/routes/settings.tsx:466 |
| revokeNodeEnrollment | DELETE /nodes/enrollments/{id} | separate installation invocation | web/src/components/node-controls.tsx:328 |
| rollbackApplication | POST /applications/{id}/rollback | dedicated workflow | web/src/components/application-workspace.tsx:202 |
| rotateExternalDatabaseCredentials | PUT /external-databases/{id} | generic scoped invocation | web/src/routes/databases.external.$externalDatabaseId.edit.tsx:40 |
| rotateKey | POST /keys/{id}/rotate | separate installation invocation | web/src/routes/settings.tsx:608 |
| rotateSiteCheckURL | POST /site-checks/{id}/check-in-url | generic scoped invocation | web/src/components/site-check-detail.tsx:324 |
| runSourceBuild | POST /builds/{id}/run | generic scoped invocation | web/src/routes/builds.$buildId.tsx:642 |
| saveAgentPolicyDraft | PUT /agent-policies/{id}/draft | human or protocol prerequisite | web/src/lib/agent-policies.ts:92 |
| saveHuggingFaceToken | PUT /models/hugging-face/token | human or protocol prerequisite | web/src/components/model-hugging-face.tsx:406 |
| scaleService | POST /applications/{id}/services/{service}/scale | generic scoped invocation | No literal typed call |
| setAppearance | PATCH /settings/appearance | separate installation invocation | No literal typed call |
| setPlatformMigrationVariables | PUT /migrations/{id}/variables | human or protocol prerequisite | web/src/routes/applications.migrate.tsx:469 |
| setProjectMember | PUT /projects/{project}/members | separate installation invocation | web/src/components/team-settings.tsx:341<br>web/src/components/team-settings.tsx:377 |
| setProxy | PATCH /settings/haproxy | separate installation invocation | web/src/components/proxy-settings.tsx:214 |
| setSlackChannel | PUT /integrations/slack/channel | separate installation invocation | web/src/components/slack-settings.tsx:881 |
| setSlackEvents | PUT /integrations/slack/events | separate installation invocation | web/src/components/slack-settings.tsx:868 |
| setSource | PUT /applications/{id}/source | generic scoped invocation | web/src/components/application-source.tsx:306 |
| setTeamMember | PUT /teams/{id}/members/{user} | separate installation invocation | web/src/components/team-settings.tsx:264 |
| setTeamUsername | PUT /teams/{id}/members/{user}/username | separate installation invocation | web/src/components/team-settings.tsx:457 |
| setupInstallerOwner | POST /auth/setup | human or protocol prerequisite | No literal typed call |
| simulateAgentPolicy | POST /agent-policies/simulate | human or protocol prerequisite | web/src/lib/agent-policies.ts:125 |
| stageApplicationDraft | PUT /applications/{id}/draft | generic scoped invocation | web/src/components/deploy-dialog.tsx:414 |
| startDeviceAuthorization | POST /auth/device/start | human or protocol prerequisite | No literal typed call |
| startGitHubAppManifest | POST /git/github/start | human or protocol prerequisite | web/src/components/git-app-setup.tsx:108 |
| startGitSourceOAuth | POST /git/connections/{id}/authorize | human or protocol prerequisite | web/src/components/git-oauth.tsx:56 |
| startPlatformMigration | POST /migrations/{id}/start | human or protocol prerequisite | web/src/routes/applications.migrate.tsx:557 |
| startProviderLogin | GET /auth/oauth/{provider}/start | human or protocol prerequisite | No literal typed call |
| startServiceMove | POST /applications/{id}/services/{service}/move | generic scoped invocation | web/src/components/move-service-dialog.tsx:81 |
| startVolumeResize | POST /applications/{id}/volume-resizes | generic scoped invocation | web/src/components/volume-resize.tsx:203 |
| stopService | POST /applications/{id}/services/{service}/stop | generic scoped invocation | No literal typed call |
| streamEvents | GET /deployments/{id}/events | dedicated workflow | No literal typed call |
| streamHostTerminal | GET /nodes/{node}/terminal/{session}/output | dedicated workflow | No literal typed call |
| streamLogs | GET /applications/{id}/logs | dedicated workflow | web/src/components/service-inspector.tsx:396<br>web/src/components/application-workspace.tsx:95 |
| switchoverOracleDatabase | POST /databases/{id}/switchover | generic scoped invocation | web/src/routes/databases.$databaseId.switchover.tsx:81 |
| syncRegistry | POST /registries/{name}/sync | generic scoped invocation | web/src/components/registry-settings.tsx:112 |
| terminalInput | POST /applications/{id}/services/{service}/terminal/{session}/input | dedicated workflow | No literal typed call |
| terminalOutput | GET /applications/{id}/services/{service}/terminal/{session}/output | dedicated workflow | No literal typed call |
| testActionsCapacity | POST /settings/actions-capacity/{name}/test | separate installation invocation | web/src/components/actions-capacity-settings.tsx:402 |
| testBackupDestination | POST /backup-destinations/{id}/test | generic scoped invocation | web/src/routes/backups.tsx:535 |
| testDeploymentNotification | POST /applications/{id}/notifications/{target}/test | dedicated workflow | web/src/routes/applications.$applicationId.notifications.tsx:183 |
| testInstallationSMTP | POST /installation/smtp/test | separate installation invocation | web/src/components/smtp-settings.tsx:97 |
| testServiceBinding | POST /applications/{id}/services/{service}/bindings/{variable}/test | generic scoped invocation | web/src/components/binding-connection-test.tsx:95 |
| testSiteCheck | POST /site-checks/test | generic scoped invocation | web/src/components/site-check-form.tsx:162 |
| testSlack | POST /integrations/slack/test | separate installation invocation | web/src/components/slack-settings.tsx:303 |
| updateBackupDestination | PUT /backup-destinations/{id} | generic scoped invocation | web/src/components/backup-destination-form.tsx:113 |
| updateBackupSchedule | PUT /backup-schedules/{id} | generic scoped invocation | web/src/components/backup-schedule-form.tsx:109 |
| updateCustomRole | PUT /roles/{role} | separate installation invocation | web/src/components/pro-access.tsx:192 |
| updateDeploymentNotification | PUT /applications/{id}/notifications/{target} | dedicated workflow | web/src/routes/applications.$applicationId.notifications.tsx:158 |
| updateGitConnection | PUT /git/connections/{id} | generic scoped invocation | web/src/components/git-connections.tsx:432 |
| updateOrganizationSecurity | PUT /organization/security | separate installation invocation | web/src/components/pro-access.tsx:378 |
| updateProfile | PATCH /auth/profile | human or protocol prerequisite | web/src/routes/settings.profile.tsx:59 |
| updateRegistry | PUT /registries/{name} | generic scoped invocation | web/src/components/registry-settings.tsx:261 |
| updateSiteCheck | PUT /site-checks/{id} | generic scoped invocation | web/src/components/site-check-form.tsx:187<br>web/src/components/site-check-detail.tsx:84 |
| updateSourceBuild | PUT /builds/{id} | generic scoped invocation | web/src/components/build-form.tsx:444 |
| updateStatusPage | PUT /status-pages/{id} | generic scoped invocation | web/src/components/status-page-form.tsx:133 |
| updateUser | PATCH /users/{id} | separate installation invocation | web/src/components/team-settings.tsx:1159 |
| updateVirtualNetwork | PUT /virtual-networks/{name} | generic scoped invocation | web/src/components/virtual-network-form.tsx:206 |
| upgradeInstallation | POST /installation/upgrade | separate installation invocation | web/src/components/installation.tsx:171 |
| uploadBackendCertificate | POST /applications/{id}/services/{service}/certificates | dedicated workflow | web/src/components/backend-certificate-form.tsx:60 |
| uploadDatabaseImport | PUT /backup-imports/{id}/archive | dedicated workflow | No literal typed call |
| verifyApplicationDomain | POST /applications/{id}/domains/{hostname}/verify | generic scoped invocation | web/src/routes/applications.$applicationId.domains.tsx:496 |
| verifyRegistration | POST /auth/register/verify | human or protocol prerequisite | No literal typed call |
| verifySessionMFA | POST /auth/mfa/verify | human or protocol prerequisite | web/src/components/account-settings.tsx:511 |
| volumeResizeAction | POST /applications/{id}/volume-resizes/{resize}/{action} | generic scoped invocation | web/src/components/volume-resize.tsx:233 |
| writeHostTerminal | POST /nodes/{node}/terminal/{session}/input | dedicated workflow | No literal typed call |
