"""Hakopod Models: catalog models served by Ollama behind one model gateway."""

I64 = {'type': 'integer', 'format': 'int64'}
def enum(*values): return {'type': 'string', 'enum': list(values)}
def parallel(description): return {**I64, 'enum': [1, 2, 4], 'description': description}
REQUESTS_AT_ONCE = ('Requests a chat model answers at once. Each one reserves memory for a whole context. '
                    'Leave it out to let the fit check choose for a new model, or to keep the number of a deployed one.')

schemas['ServiceBinding']['properties'].update({
    'model_gateway': {**enum('url', 'key'), 'description': 'Resolve this variable to the model gateway address or to this application\'s gateway key.'},
    'models': {**array(S), 'description': 'Gateway model names this key may call. Used with model_gateway = "key".'},
})
# A model gateway binding has no protocol; the server checks every other kind.
schemas['ServiceBinding'].pop('required', None)
schemas['ModelFit'] = obj({
    'verdict': enum('fits', 'does_not_fit', 'unknown'),
    'accelerator': enum('cpu', 'gpu'), 'node': S,
    'reasons': array(S), 'warnings': array(S),
    'required_memory_bytes': I64, 'available_memory_bytes': I64,
    'required_vram_bytes': I64, 'available_vram_bytes': I64,
    'required_disk_bytes': I64, 'available_disk_bytes': I64,
    'gpu_product': S, 'weights_cached': B,
    'performance': obj({'class': enum('cpu', 'gpu', 'unknown'), 'low_tokens_per_second': I, 'high_tokens_per_second': I, 'note': S},
                       ['class', 'low_tokens_per_second', 'high_tokens_per_second', 'note']),
    'suggestion': obj({'catalog_id': S, 'quant': S, 'context': I64,
                       'parallel_requests': parallel('Set when the request asked for more than one request at once.'),
                       'accelerator': enum('cpu', 'gpu'), 'message': S}, ['message']),
    'capacity_hidden': {**B, 'description': 'True for people who are not installation administrators. The available values are then -1 and the reasons do not name other servers.'},
}, ['verdict', 'accelerator', 'node', 'reasons', 'warnings', 'required_memory_bytes', 'available_memory_bytes', 'required_vram_bytes', 'available_vram_bytes', 'required_disk_bytes', 'available_disk_bytes', 'weights_cached', 'performance'])
schemas['ModelCatalogQuant'] = obj({
    'name': S, 'reference': S, 'digest': S, 'download_bytes': I64, 'minimum_ram_bytes': I64, 'minimum_vram_bytes': I64,
    'fit': ref('ModelFit'),
}, ['name', 'reference', 'digest', 'download_bytes', 'minimum_ram_bytes', 'minimum_vram_bytes'])
schemas['ModelCatalogEntry'] = obj({
    'id': S, 'name': S, 'family': S, 'kind': enum('chat', 'embedding'), 'description': S, 'parameters': S,
    'license': S, 'license_url': S, 'context_length': I64, 'default_context': I64, 'contexts': array(I64),
    'gpu_recommended': B, 'default_quant': S, 'quants': array(ref('ModelCatalogQuant')),
}, ['id', 'name', 'family', 'kind', 'description', 'parameters', 'license', 'license_url', 'context_length', 'default_context', 'contexts', 'gpu_recommended', 'default_quant', 'quants'])
schemas['ModelCatalog'] = obj({
    'version': S, 'items': array(ref('ModelCatalogEntry')),
    'gateway_status': enum('absent', 'deploying', 'ready', 'error'),
    'inventory_available': {**B, 'description': 'False when Kubernetes could not be read; entries then carry no fit.'},
}, ['version', 'items', 'gateway_status', 'inventory_available'])
schemas['ModelSelection'] = obj({
    'catalog_id': S, 'quant': S, 'reference': S, 'digest': S, 'kind': enum('chat', 'embedding'), 'context': I64,
    'parallel_requests': parallel('Requests the model answers at once. Missing means one.'),
    'accelerator': enum('cpu', 'gpu'), 'node': S, 'volume_gib': I64, 'memory_mib': I64, 'cpu_request': S, 'cpu_limit': S,
    'download_bytes': {**I64, 'description': 'Size of the approved download.'},
}, ['catalog_id', 'quant', 'reference', 'digest', 'kind', 'context', 'accelerator', 'node', 'volume_gib', 'memory_mib', 'cpu_request', 'cpu_limit'])
schemas['ModelProgress'] = obj({'completed_bytes': I64, 'total_bytes': I64}, ['completed_bytes', 'total_bytes'])
schemas['Model'] = obj({
    'id': S, 'project': S, 'environment': S, 'name': S, 'application_id': S, 'application': S, 'engine': S,
    'selection': ref('ModelSelection'), 'desired': enum('running', 'stopped', 'deleted'), 'revision': I64,
    'status': enum('deploying', 'downloading', 'loading', 'publishing', 'ready', 'error', 'stopping', 'stopped', 'deleting', 'deleted'),
    'error_code': S, 'message': S, 'next_step': S,
    'upstream_digest': {**S, 'description': 'The manifest digest the registry has now. Set only while error_code is upstream_changed.'},
    'progress': ref('ModelProgress'),
    'weights_cached': B, 'published': B, 'attempts': I, 'next_attempt_at': T, 'observed_at': T, 'created_at': T, 'updated_at': T,
    'internal_url': {**S, 'description': 'OpenAI-compatible base URL for applications in this installation.'},
    'public_url': {**S, 'description': 'OpenAI-compatible base URL on the internet, when an administrator enabled it.'},
}, ['id', 'project', 'environment', 'name', 'application_id', 'application', 'engine', 'selection', 'desired', 'revision', 'status', 'progress', 'weights_cached', 'published', 'attempts', 'created_at', 'updated_at'])
schemas['ModelRequest'] = obj({
    'project': S, 'environment': S, 'name': {'type': 'string', 'pattern': '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'},
    'catalog_id': S, 'quant': S, 'context': I64, 'parallel_requests': parallel(REQUESTS_AT_ONCE), 'accelerator': enum('auto', 'cpu', 'gpu'), 'node': S,
}, ['project', 'environment', 'name', 'catalog_id', 'quant'])
schemas['ModelEffect'] = obj({
    'kind': enum('workload', 'volume', 'gateway', 'route', 'domain', 'key', 'environment'),
    'action': enum('create', 'update', 'keep', 'delete'), 'name': S, 'detail': S,
}, ['kind', 'action', 'name', 'detail'])
schemas['ModelPlan'] = obj({
    **schemas['Plan']['properties'],
    'request': ref('ModelRequest'), 'selection': ref('ModelSelection'), 'fit': ref('ModelFit'), 'effects': array(ref('ModelEffect')),
    'plan_digest': {**S, 'description': 'Send this back unchanged. Deployment is refused if the plan would now differ.'},
}, [*schemas['Plan']['required'], 'request', 'selection', 'fit', 'effects', 'plan_digest'])
schemas['ModelConnectionRequest'] = obj({
    'application_id': S, 'service': S, 'disconnect': B,
    'url_variable': S, 'key_variable': S, 'model_variable': {**S, 'description': 'Optional plain variable that receives the model name.'},
}, ['application_id', 'service'])
schemas['ModelConnectionPlan'] = obj({
    'model_id': S, 'model_name': S, 'application_id': S, 'application_name': S, 'expected_revision': I64,
    'service': S, 'spec': ref('Spec'), 'changes': array(ref('Change')), 'warnings': array(S),
    'effects': array(ref('ModelEffect')), 'plan_digest': S,
}, ['model_id', 'model_name', 'application_id', 'application_name', 'expected_revision', 'service', 'spec', 'changes', 'warnings', 'effects', 'plan_digest'])
schemas['ModelConnection'] = obj({
    'application_id': S, 'application_name': S, 'project': S, 'environment': S, 'service': S, 'variables': array(S),
}, ['application_id', 'application_name', 'project', 'environment', 'service', 'variables'])
schemas['ModelKey'] = obj({
    'id': S, 'kind': enum('application', 'access'), 'name': S, 'application_id': S, 'model_id': S, 'models': array(S),
    'requests_per_minute': I64, 'created_at': T,
}, ['id', 'kind', 'name', 'models', 'requests_per_minute', 'created_at'])
schemas['ModelKeyCreated'] = obj({'key': ref('ModelKey'), 'value': {**S, 'readOnly': True, 'description': 'Shown once.'}}, ['key', 'value'])
schemas['ModelGateway'] = obj({
    'application_id': S, 'public': B, 'status': enum('absent', 'deploying', 'ready', 'error'), 'message': S, 'observed_at': T,
    'version': S, 'hostname': S, 'internal_url': S, 'public_url': S,
}, ['public', 'status', 'version', 'internal_url'])
schemas['ModelGatewayPlan'] = obj({
    **schemas['Plan']['properties'], 'public': B, 'effects': array(ref('ModelEffect')), 'plan_digest': S,
}, [*schemas['Plan']['required'], 'public', 'effects', 'plan_digest'])

route('/models/catalog', 'get', 'listModelCatalog', ref('ModelCatalog'))
route('/models', 'get', 'listModels', items('Model'), scope=True)
route('/models', 'post', 'deployModel', ref('Model'), obj({
    'request': ref('ModelRequest'), 'plan_digest': S, 'acknowledge_unknown_fit': B,
}, ['request', 'plan_digest']), '202', idem=True)
route('/models/plan', 'post', 'planModel', ref('ModelPlan'), ref('ModelRequest'))
route('/models/{id}', 'get', 'getModel', ref('Model'))
route('/models/{id}', 'delete', 'deleteModel', ref('Model'), obj({
    'confirm_name': S, 'weights': enum('keep', 'delete'),
}, ['confirm_name', 'weights']), '202', idem=True)
route('/models/{id}/plan', 'post', 'planModelChange', ref('ModelPlan'), obj({'context': I64, 'parallel_requests': parallel(REQUESTS_AT_ONCE)}))
route('/models/{id}/deploy', 'post', 'deployModelChange', ref('Model'), obj({
    'context': I64, 'parallel_requests': parallel(REQUESTS_AT_ONCE), 'plan_digest': S, 'acknowledge_unknown_fit': B,
}, ['plan_digest']), '202', idem=True)
route('/models/{id}/retry', 'post', 'retryModel', ref('Model'), obj({
    'accept_digest': {**S, 'description': 'Approve this changed upstream manifest digest before retrying.'},
}), '202')
route('/models/{id}/connections', 'get', 'listModelConnections', items('ModelConnection'))
route('/models/{id}/connection-plan', 'post', 'planModelConnection', ref('ModelConnectionPlan'), ref('ModelConnectionRequest'))
route('/models/{id}/connect', 'post', 'connectModel', ref('Deployment'), obj({
    'connection': ref('ModelConnectionRequest'), 'plan_digest': S, 'confirm_application': S,
}, ['connection', 'plan_digest', 'confirm_application']), '202', idem=True)
route('/models/{id}/keys', 'get', 'listModelKeys', items('ModelKey'))
route('/models/{id}/keys', 'post', 'createModelKey', ref('ModelKeyCreated'), obj({
    'name': {'type': 'string', 'minLength': 1, 'maxLength': 64}, 'requests_per_minute': {**I64, 'minimum': 0, 'maximum': 100000},
}, ['name']), '201')
route('/models/{id}/keys/{key_id}', 'delete', 'deleteModelKey', obj({'deleted': B}, ['deleted']))
route('/model-gateway', 'get', 'getModelGateway', ref('ModelGateway'))
route('/model-gateway/plan', 'post', 'planModelGateway', ref('ModelGatewayPlan'), obj({'public': B}, ['public']))
route('/model-gateway/deploy', 'post', 'deployModelGateway', ref('ModelGateway'), obj({'public': B, 'plan_digest': S}, ['public', 'plan_digest']), '202', idem=True)
