package models

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"math/bits"
	"slices"
	"strings"
	"unicode"
)

// A GGUF file comes from whoever published it, so every length, count and offset
// here is an unchecked claim until it is compared with a limit. Nothing is
// allocated from a claimed size.
const (
	// ggufHeaderLimit is above every header we have seen. Most of a header is the
	// tokenizer's word list; one with 260,000 entries takes about 16 MB.
	ggufHeaderLimit = 64 << 20
	// ggufPartLimit is for the later parts of a split model. They repeat neither
	// the word list nor the description, so only the list of tensors is left.
	ggufPartLimit     = 8 << 20
	ggufMaxKeys       = 4096
	ggufMaxTensors    = 1 << 16
	ggufMaxKeyBytes   = 256
	ggufMaxTensorName = 64
	ggufMaxText       = 1024 // of a value we keep; a longer one is skipped
	ggufMaxLayers     = 1024
	ggufMaxKept       = 256 << 10 // of one header in memory; real ones take about 10 KB
	ggufMaxFile       = int64(1) << 45
)

// errGGUF marks a file that is not a usable model, as opposed to one that could
// not be read.
var errGGUF = errors.New("the file is not a usable GGUF model")

func badGGUF(format string, values ...any) error {
	return fmt.Errorf("%w: %s", errGGUF, fmt.Sprintf(format, values...))
}

// ggufHeader is what Hakopod keeps from a file. Texts are printable and short.
type ggufHeader struct {
	texts   map[string]string
	numbers map[string]int64
	lists   map[string][]int64 // small arrays of whole numbers or booleans
	present map[string]bool    // every key

	parameters int64
	expert     int64 // bytes of tensors that hold all the experts of a layer
	tensors    int64
	kept       int64 // about how much memory all of this takes
	dataBytes  int64 // of the tensor data
	end        int64 // where the last tensor ends in the file
}

const (
	ggufUint8 = iota
	ggufInt8
	ggufUint16
	ggufInt16
	ggufUint32
	ggufInt32
	ggufFloat32
	ggufBool
	ggufString
	ggufArray
	ggufUint64
	ggufInt64
	ggufFloat64
)

var ggufSizes = [...]int64{1, 1, 2, 2, 4, 4, 4, 1, 0, 0, 8, 8, 8}

// ggufReader counts what it read and stops at a limit.
type ggufReader struct {
	in    *bufio.Reader
	limit int64
	read  int64
	err   error
}

func (r *ggufReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func (r *ggufReader) take(n int64) bool {
	if r.err != nil {
		return false
	}
	if n < 0 || n > r.limit-r.read {
		r.fail(badGGUF("its header is larger than %d MiB", r.limit>>20))
		return false
	}
	r.read += n
	return true
}

func (r *ggufReader) ended(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return badGGUF("it ends inside its header")
	}
	return err
}

func (r *ggufReader) uint(size int64) uint64 {
	var data [8]byte
	if !r.take(size) {
		return 0
	}
	if _, err := io.ReadFull(r.in, data[:size]); err != nil {
		r.fail(r.ended(err))
		return 0
	}
	return binary.LittleEndian.Uint64(data[:])
}

func (r *ggufReader) skip(n int64) {
	if !r.take(n) {
		return
	}
	// n is at most the limit after take, so it fits an int.
	if _, err := r.in.Discard(int(n)); err != nil {
		r.fail(r.ended(err))
	}
}

// text reads a string. A string longer than limit is skipped and reported as
// not kept.
func (r *ggufReader) text(limit int64) (string, bool) {
	length := r.uint(8)
	if length > ggufHeaderLimit {
		r.fail(badGGUF("a text in its header is too long"))
		return "", false
	}
	if int64(length) > limit {
		r.skip(int64(length))
		return "", false
	}
	if !r.take(int64(length)) {
		return "", false
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(r.in, data); err != nil {
		r.fail(r.ended(err))
		return "", false
	}
	return string(data), true
}

// number returns a value as a whole number. ok is false for a float and for a
// number that does not fit.
func (r *ggufReader) number(kind uint32) (value int64, ok bool) {
	raw := r.uint(ggufSizes[kind])
	switch kind {
	case ggufInt8:
		return int64(int8(raw)), true
	case ggufInt16:
		return int64(int16(raw)), true
	case ggufInt32:
		return int64(int32(raw)), true
	case ggufFloat32, ggufFloat64:
		return 0, false
	case ggufBool:
		if raw > 1 {
			r.fail(badGGUF("a true or false value in its header is neither"))
		}
	}
	return int64(raw), kind == ggufInt64 || raw <= math.MaxInt64
}

// readGGUF reads one header up to and including the tensor list. size is the
// whole file's size as the Hub states it, and limit is how much of it to read.
func readGGUF(in io.Reader, size, limit int64) (*ggufHeader, error) {
	r := &ggufReader{in: bufio.NewReaderSize(in, 64<<10), limit: limit}
	h := &ggufHeader{texts: map[string]string{}, numbers: map[string]int64{}, lists: map[string][]int64{}, present: map[string]bool{}}
	magic, version := uint32(r.uint(4)), uint32(r.uint(4))
	if r.err != nil {
		return nil, r.err
	}
	if magic != 0x46554747 { // "GGUF"
		return nil, badGGUF("it does not start like one")
	}
	if version != 2 && version != 3 {
		if swapped := bits.ReverseBytes32(version); swapped == 2 || swapped == 3 {
			return nil, badGGUF("it is written for big-endian processors")
		}
		return nil, badGGUF("its format version %d is not supported", version)
	}
	tensors, keys := r.uint(8), r.uint(8)
	if r.err == nil && (tensors > ggufMaxTensors || keys > ggufMaxKeys) {
		return nil, badGGUF("its header lists too many entries")
	}
	for range keys {
		if r.value(h); r.err != nil {
			return nil, r.err
		}
	}
	if err := r.tensorList(h, int64(tensors), size); err != nil {
		return nil, err
	}
	return h, nil
}

// keep counts what stays in memory. Thousands of short lists fit into a header
// that is otherwise within every limit, and no real model has them.
func (r *ggufReader) keep(h *ggufHeader, n int) {
	if h.kept += int64(n); h.kept > ggufMaxKept {
		r.fail(badGGUF("its header describes far more than any known model does"))
	}
}

func (r *ggufReader) value(h *ggufHeader) {
	key, ok := r.text(ggufMaxKeyBytes)
	kind := uint32(r.uint(4))
	switch {
	case r.err != nil:
		return
	case !ok || key == "":
		r.fail(badGGUF("a name in its header is empty or too long"))
		return
	case h.present[key]:
		r.fail(badGGUF("a name in its header is repeated"))
		return
	case kind > ggufFloat64:
		r.fail(badGGUF("a value in its header has an unknown type"))
		return
	}
	h.present[key] = true
	r.keep(h, len(key)+128) // with its places in two maps
	switch kind {
	case ggufString:
		if text, kept := r.text(ggufMaxText); kept {
			// A copy, because a part of text would hold on to all of it.
			h.texts[key] = strings.Clone(printable(text, 200))
			r.keep(h, len(h.texts[key]))
		}
	case ggufArray:
		r.array(h, key)
	default:
		if n, whole := r.number(kind); whole {
			h.numbers[key] = n
		}
	}
}

func (r *ggufReader) array(h *ggufHeader, key string) {
	kind, count := uint32(r.uint(4)), r.uint(8)
	switch {
	case r.err != nil:
	case kind == ggufArray || kind > ggufFloat64:
		r.fail(badGGUF("a list in its header has an unsupported type"))
	case count > ggufHeaderLimit:
		r.fail(badGGUF("a list in its header is too long"))
	case kind == ggufString:
		for range count {
			if r.text(0); r.err != nil {
				return
			}
		}
	case count > ggufMaxLayers || kind == ggufFloat32 || kind == ggufFloat64:
		r.skip(int64(count) * ggufSizes[kind])
	default:
		list := make([]int64, 0, count) // at most ggufMaxLayers
		for range count {
			n, whole := r.number(kind)
			if r.err != nil {
				return
			}
			if !whole {
				n = math.MaxInt64
			}
			list = append(list, n)
		}
		h.lists[key] = list
		r.keep(h, 8*len(list))
	}
}

// tensorList checks that each tensor has a type the engine still reads and that
// all of them lie inside the file, so a cut-off upload is found before it is
// downloaded.
func (r *ggufReader) tensorList(h *ggufHeader, count, size int64) error {
	alignment, stated := h.numbers["general.alignment"]
	if !stated {
		alignment = 32
	}
	if alignment < 8 || alignment > 1<<16 || alignment&(alignment-1) != 0 {
		return badGGUF("its alignment is invalid")
	}
	// Hashes, because 65,536 names take several megabytes.
	names, seed := map[uint64]bool{}, maphash.MakeSeed()
	for range count {
		name, ok := r.text(ggufMaxTensorName - 1)
		dimensions := r.uint(4)
		if r.err != nil {
			return r.err
		}
		hash := maphash.String(seed, name)
		if !ok || name == "" || names[hash] {
			return badGGUF("a tensor name is empty, too long or repeated")
		}
		names[hash] = true
		if dimensions > 4 {
			return badGGUF("a tensor has too many dimensions")
		}
		elements, row := int64(1), int64(1)
		for i := range dimensions {
			n := r.uint(8)
			if n == 0 || n > uint64(ggufMaxFile) || r.err != nil {
				if r.err != nil {
					return r.err
				}
				return badGGUF("a tensor has an invalid size")
			}
			if i == 0 {
				row = int64(n)
			}
			high, low := bits.Mul64(uint64(elements), n)
			if high != 0 || low > uint64(ggufMaxFile) {
				return badGGUF("a tensor has an invalid size")
			}
			elements = int64(low)
		}
		kind, offset := uint32(r.uint(4)), r.uint(8)
		if r.err != nil {
			return r.err
		}
		block, known := ggmlTypes[kind]
		if !known {
			return badGGUF("it uses a weight format (%d) that the model engine cannot read", kind)
		}
		if row%block.elements != 0 {
			return badGGUF("a tensor does not match its weight format")
		}
		// At most 2^45 elements of 8 bytes, so this cannot overflow.
		bytes := elements / block.elements * block.bytes
		if offset != uint64(h.dataBytes) {
			return badGGUF("its tensors are not stored one after another")
		}
		if bytes > ggufMaxFile-h.dataBytes {
			return badGGUF("it is too large")
		}
		h.end = h.dataBytes + bytes
		h.dataBytes = alignUp(h.end, alignment)
		h.parameters += elements
		h.tensors++
		if strings.Contains(name, "_exps") {
			h.expert += bytes
		}
	}
	if r.err != nil {
		return r.err
	}
	h.end += alignUp(r.read, alignment)
	if h.end > size {
		return badGGUF("the file is cut off: its header describes %d bytes and the Hub has %d", h.end, size)
	}
	return nil
}

func alignUp(n, alignment int64) int64 { return (n + alignment - 1) &^ (alignment - 1) }

func printable(text string, limit int) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || r == unicode.ReplacementChar
	}), " ")
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit])
	}
	return text
}

// ggufModel is one model, from one file or from all the parts of a split one.
type ggufModel struct {
	Architecture  string
	Kind          string // chat or embedding
	ContextLength int64
	Parameters    int64
	BytesPerToken int64
	ActivePercent int64
	ChatTemplate  bool
}

// usable refuses what the first part of a model with this many parts already
// rules out, before the other parts are read.
func (h *ggufHeader) usable(parts int) error {
	switch kind := h.texts["general.type"]; {
	case kind == "adapter" || h.present["adapter.type"]:
		return badGGUF("it is a LoRA adapter, not a complete model")
	case kind == "mmproj" || h.texts["general.architecture"] == "clip":
		return badGGUF("it is only the image or audio part of a model")
	case kind == "imatrix":
		return badGGUF("it is measurement data for making other files, not a model")
	case kind != "" && kind != "model":
		return badGGUF("it is not a language model")
	}
	if count := max(1, h.numbers["split.count"]); count != int64(parts) {
		return badGGUF("it has %d parts and the repository lists %d", count, parts)
	}
	arch := h.texts["general.architecture"]
	if arch == "" {
		return badGGUF("it does not state its architecture")
	}
	if !ggufArchitectures[arch] {
		return badGGUF("the model engine does not support the architecture %q for chat or embeddings", printable(arch, 40))
	}
	if h.texts["tokenizer.ggml.model"] == "" || h.texts["tokenizer.ggml.model"] == "no_vocab" || !h.present["tokenizer.ggml.tokens"] {
		return badGGUF("it has no tokenizer")
	}
	return nil
}

// describeGGUF reads the facts for the fit check. headers holds every part of a
// split model, in order.
func describeGGUF(headers []*ggufHeader) (ggufModel, error) {
	h := headers[0]
	if err := h.usable(len(headers)); err != nil {
		return ggufModel{}, err
	}
	if err := checkSplit(headers); err != nil {
		return ggufModel{}, err
	}
	arch := h.texts["general.architecture"]
	m := ggufModel{Architecture: arch, Kind: kindChat, ChatTemplate: h.present["tokenizer.chat_template"]}
	pooling, pooled := h.numbers[arch+".pooling_type"]
	switch {
	case pooled && (pooling == 1 || pooling == 2 || pooling == 3):
		m.Kind = kindEmbedding
	case pooled && pooling == 4:
		return ggufModel{}, badGGUF("it is a reranking model, which Hakopod cannot serve")
	case h.present[arch+".pooling_type"]:
		return ggufModel{}, badGGUF("it is an embedding model that does not combine its output into one embedding")
	case ggufEncoders[arch]:
		return ggufModel{}, badGGUF("it is an embedding model that does not state how it combines its output")
	}
	m.ContextLength = h.numbers[arch+".context_length"]
	if m.ContextLength < 1 || m.ContextLength > maxCatalogContext {
		return ggufModel{}, badGGUF("its context length is missing or out of range")
	}
	var total, expert int64
	for _, part := range headers {
		m.Parameters += part.parameters
		total += part.dataBytes
		expert += part.expert
	}
	var err error
	if m.BytesPerToken, err = h.contextBytes(arch); err != nil {
		return ggufModel{}, err
	}
	experts, used := h.numbers[arch+".expert_count"], h.numbers[arch+".expert_used_count"]
	if experts > 0 && used > 0 && used <= experts && experts <= 1<<16 && total > 0 && expert > 0 {
		active := float64(total-expert) + float64(expert)*float64(used)/float64(experts)
		m.ActivePercent = min(100, max(1, int64(math.Ceil(100*active/float64(total)))))
	}
	return m, nil
}

func checkSplit(headers []*ggufHeader) error {
	count := int64(len(headers))
	var tensors int64
	for i, h := range headers {
		if max(1, h.numbers["split.count"]) != count || h.numbers["split.no"] != int64(i) {
			return badGGUF("its parts do not belong together")
		}
		tensors += h.tensors
	}
	if want := headers[0].numbers["split.tensors.count"]; count > 1 && want != tensors {
		return badGGUF("its parts do not hold all of the model")
	}
	if tensors == 0 {
		return badGGUF("it holds no weights")
	}
	return nil
}

// contextBytes is the memory one token of context takes: a 16-bit key and value
// in each layer. scripts/update-model-catalog.py works it out the same way and
// says why this is an upper bound.
func (h *ggufHeader) contextBytes(arch string) (int64, error) {
	get := func(name string, limit int64) (int64, bool) {
		n, ok := h.numbers[arch+"."+name]
		return n, ok && n >= 0 && n <= limit
	}
	layers, ok := get("block_count", ggufMaxLayers)
	width, known := get("embedding_length", 1<<20)
	if !ok || layers < 1 || !known || width < 1 {
		return 0, badGGUF("its header does not describe its layers")
	}
	perLayer := func(name string, limit int64) ([]int64, bool) {
		if list, ok := h.lists[arch+"."+name]; ok {
			bad := func(n int64) bool { return n < 0 || n > limit }
			return list, int64(len(list)) == layers && !slices.ContainsFunc(list, bad)
		}
		n, ok := get(name, limit)
		return slices.Repeat([]int64{n}, int(layers)), ok
	}
	heads, ok := perLayer("attention.head_count", 1<<14)
	if !ok {
		return 0, badGGUF("its header does not describe its attention, so its memory use is unknown")
	}
	kv := heads
	if h.present[arch+".attention.head_count_kv"] {
		if kv, ok = perLayer("attention.head_count_kv", 1<<14); !ok {
			return 0, badGGUF("its header does not describe its attention, so its memory use is unknown")
		}
	}
	const longest = 1 << 20
	size := func(name string, layer int) (int64, bool) {
		if h.present[arch+"."+name] {
			return get(name, longest)
		}
		if heads[layer] == 0 {
			return width, true
		}
		return width / heads[layer], true
	}
	windowed := h.lists[arch+".attention.sliding_window_pattern"]
	if len(windowed) != int(layers) {
		windowed = nil // a single number means a pattern the engine knows; count every layer in full
	}
	var total int64
	for i := range int(layers) {
		if kv[i] == 0 {
			continue
		}
		suffix := ""
		if windowed != nil && windowed[i] != 0 && h.present[arch+".attention.key_length_swa"] && h.present[arch+".attention.value_length_swa"] {
			suffix = "_swa"
		}
		key, ok := size("attention.key_length"+suffix, i)
		value, known := size("attention.value_length"+suffix, i)
		if !ok || !known {
			return 0, badGGUF("its header has an invalid attention size")
		}
		// 1024 layers of 2^14 heads of 2^21 values of 2 bytes stay below 2^47.
		total += 2 * kv[i] * (key + value)
	}
	if total < 1 || total > maxBytesPerToken {
		return 0, badGGUF("its memory use for a conversation cannot be worked out")
	}
	return total, nil
}
