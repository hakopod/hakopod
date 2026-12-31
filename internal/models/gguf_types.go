package models

// The tables in this file describe llama.cpp b13665, the release inside the
// pinned Ollama image (see ollamaImage). Check both when that image changes:
// ggmlTypes against ggml.h, ggml.c and ggml-common.h, the architectures against
// LLM_ARCH_NAMES in llama-arch.cpp.

type ggmlType struct{ elements, bytes int64 } // of one block

// ggmlTypes has no entry for formats that llama.cpp removed, such as Q4_0_4_4.
var ggmlTypes = map[uint32]ggmlType{
	0:   {1, 4},     // F32
	1:   {1, 2},     // F16
	2:   {32, 18},   // Q4_0
	3:   {32, 20},   // Q4_1
	6:   {32, 22},   // Q5_0
	7:   {32, 24},   // Q5_1
	8:   {32, 34},   // Q8_0
	9:   {32, 36},   // Q8_1
	10:  {256, 84},  // Q2_K
	11:  {256, 110}, // Q3_K
	12:  {256, 144}, // Q4_K
	13:  {256, 176}, // Q5_K
	14:  {256, 210}, // Q6_K
	15:  {256, 292}, // Q8_K
	16:  {256, 66},  // IQ2_XXS
	17:  {256, 74},  // IQ2_XS
	18:  {256, 98},  // IQ3_XXS
	19:  {256, 50},  // IQ1_S
	20:  {32, 18},   // IQ4_NL
	21:  {256, 110}, // IQ3_S
	22:  {256, 82},  // IQ2_S
	23:  {256, 136}, // IQ4_XS
	24:  {1, 1},     // I8
	25:  {1, 2},     // I16
	26:  {1, 4},     // I32
	27:  {1, 8},     // I64
	28:  {1, 8},     // F64
	29:  {256, 56},  // IQ1_M
	30:  {1, 2},     // BF16
	34:  {256, 54},  // TQ1_0
	35:  {256, 66},  // TQ2_0
	39:  {32, 17},   // MXFP4
	40:  {64, 36},   // NVFP4
	41:  {128, 18},  // Q1_0
	42:  {64, 18},   // Q2_0
	43:  {1, 1},     // F8_E4M3
	143: {128, 28},  // PTQ1_0
}

func nameSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// ggufEncoders only make embeddings.
var ggufEncoders = nameSet(
	"bert", "modern-bert", "nomic-bert", "nomic-bert-moe", "neo-bert", "jina-bert-v2", "jina-bert-v3", "eurobert",
	"gemma-embedding", "gemma-embedding2", "llama-embed",
)

// ggufArchitectures are the ones the engine loads and answers text or
// embeddings with. Left out on purpose: speech and image parts (clip, moshi,
// kokoro and others), T5, text diffusion (dream, llada, rnd1), draft models that
// only speed up another one (eagle3, dflash, gemma4-assistant), decision models
// (clef, vllm-decision2) and purely recurrent ones (mamba, rwkv), whose memory
// the fit check cannot work out.
var ggufArchitectures = nameSet(
	"bert", "modern-bert", "nomic-bert", "nomic-bert-moe", "neo-bert", "jina-bert-v2", "jina-bert-v3", "eurobert",
	"gemma-embedding", "gemma-embedding2", "llama-embed",

	"llama", "llama4", "deci", "falcon", "falcon-h1", "grok", "gpt2", "gptj", "gptneox", "gpt-oss", "mpt", "baichuan",
	"starcoder", "starcoder2", "refact", "bloom", "stablelm", "codeshell", "orion", "internlm2", "xverse", "dbrx",
	"qwen", "qwen2", "qwen2moe", "qwen2vl", "qwen3", "qwen3moe", "qwen3next", "qwen3vl", "qwen3vlmoe", "qwen35", "qwen35moe", "qwen4exp",
	"phi2", "phi3", "phimoe", "plamo", "plamo2", "plamo3", "minicpm", "minicpm3", "minicpm5_moe",
	"gemma", "gemma2", "gemma3", "gemma3n", "gemma4", "jamba", "command-r", "cohere2", "cohere2moe",
	"olmo", "olmo2", "olmoe", "openelm", "arctic", "muse-glimmer", "muse-spark",
	"deepseek", "deepseek2", "deepseek2-ocr", "deepseek32", "deepseek4", "deepseek41",
	"chatglm", "glm4", "glm4moe", "glm-dsa", "glm5-next", "bitnet", "jais", "jais2",
	"nemotron", "nemotron_h", "nemotron_h_moe", "exaone", "exaone4", "exaone-moe",
	"granite", "granitemoe", "granitehybrid", "graniteswitch", "granite_swa", "chameleon", "plm",
	"bailingmoe", "bailingmoe2", "bailingmoe3", "dots1", "dots3note", "arcee", "afmoe", "laguna",
	"ernie4_5", "ernie4_5-moe", "hunyuan-moe", "hunyuan-dense", "hunyuan_vl", "hy_v3", "hy_v4", "hy_v4_flash",
	"smollm3", "lfm2", "lfm2moe", "lfm3", "smallthinker", "seed_oss", "grovemoe", "apertus",
	"minimax-01", "minimax-m2", "minimax-m3", "cogvlm", "pangu-embedded", "mistral3", "mistral4", "mistral-large4",
	"paddleocr", "mimo2", "step35", "maincoder", "kimi-linear", "kimi-k3", "kimi-k31", "mellum", "nanbeige",
	"aion", "flint", "clover_moe", "maple", "xing4_0", "metis16", "quark", "zaya1", "hrm_text", "limite", "nemochonk",
	"spark2_5", "maion-coder", "talkie", "k2-horizon", "beam", "ergo", "bienenelfe1", "kolibri1", "ricursive",
	"inkling2", "inkling2_loop", "domynedge",
)
