package models

// Explain returns the plain cause and next step for a failure.
func Explain(code ErrorCode) (message, nextStep string) {
	switch code {
	case "":
		return "", ""
	case ErrDeployFailed:
		return "The model's application could not be deployed.",
			"Open the application's last deployment to see the reason, correct it, then retry."
	case ErrDownloadFailed:
		return "The model could not be downloaded from the Ollama registry.",
			"Check that the server can reach registry.ollama.ai over HTTPS, then retry. Data already downloaded is kept."
	case ErrUpstreamChanged:
		return "The model changed in the Ollama registry after this version was approved.",
			"Compare the two digests, then retry and approve the new one, or update Hakopod for a newer catalog."
	case ErrDiskLow:
		return "The server does not have enough free disk space for this model.",
			"Free enough space for the rest of the download plus 5 GiB, then retry."
	case ErrOutOfMemory:
		return "The model ran out of memory.",
			"Choose a shorter context, or deploy a smaller version of this model instead."
	case ErrEngineCrashed:
		return "The model engine stopped unexpectedly.",
			"Open the model application's logs to see why it stopped. Kubernetes restarts it automatically; retry if it does not recover."
	case ErrGPUNotUsed:
		return "The model was planned for the GPU, but the engine did not load all of it there.",
			"Check the NVIDIA runtime and device plugin on the server, then retry, or deploy the model on CPU."
	case ErrLoadFailed:
		return "The model was downloaded, but the engine could not load it.",
			"Open the model application's logs to see the reason, then retry."
	case ErrAccessDenied:
		return "Hugging Face does not give access to this model.",
			"Check the repository and the Hugging Face token saved for this environment, then retry. Data already downloaded is kept."
	case ErrGatewayUnhealthy:
		return "The model gateway is not answering, so the model's endpoint is unavailable.",
			"Check the model gateway's status and logs. Other applications are not affected."
	}
	return "The model stopped with an unknown problem.", "Open the model application's logs, then retry."
}

// ExplainFor is Explain for one model, because the advice depends on where its
// files come from.
func ExplainFor(s Selection, code ErrorCode) (message, nextStep string) {
	if s.HuggingFace == nil {
		return Explain(code)
	}
	switch code {
	case ErrDownloadFailed:
		return "The model could not be downloaded from Hugging Face.",
			"Check that the Hakopod server can reach huggingface.co over HTTPS, then retry. Data already downloaded is kept."
	case ErrUpstreamChanged:
		return "The files on Hugging Face changed after this version was approved.",
			"Look at the repository to see what changed, then retry and approve the new version, or delete this model."
	}
	return Explain(code)
}
