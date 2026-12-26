schemas['DeploymentJob'] = obj({'timeout_seconds': {'type': 'integer', 'minimum': 10, 'maximum': 900}, 'retries': {'type': 'integer', 'minimum': 0, 'maximum': 3}})
schemas['ConfigurationFile'] = obj({'mount_path': S, 'content': S, 'secret': ref('SecretRef'), 'mode': {'type': 'integer', 'enum': [288, 292]}}, ['mount_path'])
schemas['ServiceBinding'] = obj({'service': S, 'protocol': {'type': 'string', 'enum': ['http','postgres','mysql','redis','amqp']}, 'database': S, 'username': S, 'password': ref('SecretRef')}, ['protocol'])
schemas['Service']['properties'].update({'job': ref('DeploymentJob'), 'files': mapping(ref('ConfigurationFile')), 'bindings': mapping(ref('ServiceBinding')), 'database_client_profiles': mapping(S)})
schemas['Service']['properties']['startup_timeout_seconds'] = {'type': 'integer', 'minimum': 10, 'maximum': 900, 'description': 'Maximum seconds to wait for a regular service to start and become ready. Omit this field to use the installation rollout timeout.'}

schemas['HTTPEndpoint'] = obj({'port': I, 'domain': S}, ['port'])
schemas['Service']['properties']['http'] = mapping(ref('HTTPEndpoint'))
schemas['Service']['properties']['backend_http2'] = {**B, "description": "Opt-in: the ingress speaks HTTP/2 (h2) to this service's backend, for gRPC and other h2-only servers. Requires public with a port. Rejected with serverless or with named http endpoints."}
schemas['Service']['properties']['ingress_timeout_seconds'] = {'type': 'integer', 'minimum': 5, 'maximum': 3600, 'description': 'Seconds the ingress waits for this service to answer or send more data before closing the request, instead of the installation default of 30. For streaming and slow APIs. Requires public with a port; serverless services use serverless.request_timeout_seconds.'}
schemas['Service']['properties']['public_paths'] = {'type': 'array', 'maxItems': 16, 'uniqueItems': True, 'items': {'type': 'string', 'maxLength': 256, 'pattern': '^/[A-Za-z0-9._~/-]*$'}, 'description': 'Exact paths the ingress routes to this service, on every public hostname. Other paths are not routed. Omit it to route every path. Requires public.'}
schemas['ServiceStatus']['properties']['endpoints'] = mapping(S)

schemas['BuildConfig']['properties']['build_args'] = mapping(S)
schemas['BuildInput']['properties']['build_args'] = mapping(S)
