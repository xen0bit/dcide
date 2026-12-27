package d1

// The tokens a pass of each family reads, unless its own files say another
// number (clef-2's say 8192); assets.DecisionVariant.Tokens says the same to
// those who have not loaded one.
const (
	clefMaxTokens = 4096
	kevMaxTokens  = 8192
	omniMaxLength = 16384
)

// d1GPUTokens is the longest row a GPU is given of the d1 family. ONNX
// Runtime's attention there makes a matrix of 16 heads by tokens squared and
// counts it in 32 bits, which overflow at 11,585 tokens: past that it crashed
// the GPU's context, or returned an answer all the same (2026-12-23). The
// CPU has no such limit, only its memory: 23 GB for 14,500 tokens.
const d1GPUTokens = 11500
