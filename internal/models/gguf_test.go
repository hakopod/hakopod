package models

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/models/hubtest"
)

func ggufDescribe(data []byte, size int) (ggufModel, error) {
	h, err := readGGUF(bytes.NewReader(data), int64(size), ggufHeaderLimit)
	if err != nil {
		return ggufModel{}, err
	}
	return describeGGUF([]*ggufHeader{h})
}

func TestGGUFReadsAModel(t *testing.T) {
	data := hubtest.Llama("one").Bytes()
	m, err := ggufDescribe(data, len(data))
	if err != nil {
		t.Fatal(err)
	}
	// 4 layers, 2 key and value heads of 256/4 numbers each, 2 bytes per number.
	want := ggufModel{Architecture: "llama", Kind: "chat", ContextLength: 8192, Parameters: 4096, BytesPerToken: 4 * 2 * 2 * (64 + 64), ChatTemplate: true}
	if m != want {
		t.Fatalf("got %+v\nwant %+v", m, want)
	}
}

func TestGGUFContextMemory(t *testing.T) {
	llama := hubtest.Llama("x")
	for name, test := range map[string]struct {
		file hubtest.File
		want int64
	}{
		"without its own key heads": {llama.Without("llama.attention.head_count_kv"), 4 * 2 * 4 * 128},
		"stated head sizes":         {llama.Set("llama.attention.key_length", uint32(100)).Set("llama.attention.value_length", uint32(50)), 4 * 2 * 2 * 150},
		"per layer":                 {llama.Set("llama.attention.head_count_kv", []uint32{0, 1, 2, 4}), 2 * 7 * 128},
		"sliding window": {llama.Set("llama.attention.sliding_window_pattern", []bool{true, false, true, false}).
			Set("llama.attention.key_length_swa", uint32(32)).Set("llama.attention.value_length_swa", uint32(32)), 2 * 2 * (2*64 + 2*128)},
	} {
		data := test.file.Bytes()
		m, err := ggufDescribe(data, len(data))
		if err != nil || m.BytesPerToken != test.want {
			t.Errorf("%s: %d, %v; want %d", name, m.BytesPerToken, err, test.want)
		}
	}
}

func TestGGUFExpertsAreNotAllRead(t *testing.T) {
	file := hubtest.Llama("moe").Set("llama.expert_count", uint32(8)).Set("llama.expert_used_count", uint32(2))
	file.Tensors = []hubtest.Tensor{{Name: "token_embd.weight", Dimensions: []uint64{256, 2}}, {Name: "blk.0.ffn_up_exps.weight", Dimensions: []uint64{256, 14}}}
	data := file.Bytes()
	m, err := ggufDescribe(data, len(data))
	// 2/16 always, and a quarter of 14/16.
	if err != nil || m.ActivePercent != 35 {
		t.Fatalf("%+v, %v", m, err)
	}
}

func TestGGUFKind(t *testing.T) {
	bert := hubtest.Llama("bert").Set("general.architecture", "bert")
	for _, key := range []string{"block_count", "context_length", "embedding_length", "attention.head_count"} {
		bert = bert.Set("bert."+key, uint32(64))
	}
	for name, test := range map[string]struct {
		file  hubtest.File
		kind  string
		cause string
	}{
		"mean pooling":           {bert.Set("bert.pooling_type", uint32(1)), "embedding", ""},
		"last token of a llama":  {hubtest.Llama("e").Set("llama.pooling_type", uint32(3)), "embedding", ""},
		"reranker":               {bert.Set("bert.pooling_type", uint32(4)), "", "reranking"},
		"no pooling":             {bert.Set("bert.pooling_type", uint32(0)), "", "one embedding"},
		"unstated pooling":       {bert, "", "does not state"},
		"pooling of wrong type":  {bert.Set("bert.pooling_type", "mean"), "", "one embedding"},
		"adapter":                {hubtest.Llama("a").Set("general.type", "adapter"), "", "LoRA"},
		"image part":             {hubtest.Llama("a").Set("general.architecture", "clip").Without("general.type"), "", "image or audio"},
		"importance matrix":      {hubtest.Llama("a").Set("general.type", "imatrix"), "", "measurement"},
		"speech":                 {hubtest.Llama("a").Set("general.architecture", "kokoro"), "", "does not support the architecture"},
		"recurrent":              {hubtest.Llama("a").Set("general.architecture", "mamba"), "", "does not support the architecture"},
		"unknown architecture":   {hubtest.Llama("a").Set("general.architecture", "<b>new\nmodel"), "", `"<b>new model"`},
		"no architecture":        {hubtest.Llama("a").Without("general.architecture"), "", "does not state its architecture"},
		"no tokenizer":           {hubtest.Llama("a").Without("tokenizer.ggml.tokens"), "", "no tokenizer"},
		"no chat template":       {hubtest.Llama("a").Without("tokenizer.chat_template"), "chat", ""},
		"no layers":              {hubtest.Llama("a").Without("llama.block_count"), "", "its layers"},
		"no attention":           {hubtest.Llama("a").Without("llama.attention.head_count"), "", "memory use"},
		"only recurrent layers":  {hubtest.Llama("a").Set("llama.attention.head_count_kv", uint32(0)), "", "cannot be worked out"},
		"too few layers listed":  {hubtest.Llama("a").Set("llama.attention.head_count_kv", []uint32{1}), "", "memory use"},
		"huge number of layers":  {hubtest.Llama("a").Set("llama.block_count", uint32(math.MaxUint32)), "", "its layers"},
		"huge number of heads":   {hubtest.Llama("a").Set("llama.attention.head_count_kv", uint64(math.MaxUint64)), "", "memory use"},
		"huge head size":         {hubtest.Llama("a").Set("llama.attention.key_length", uint64(math.MaxInt64)), "", "attention size"},
		"negative context":       {hubtest.Llama("a").Set("llama.context_length", int32(-1)), "", "context length"},
		"huge context":           {hubtest.Llama("a").Set("llama.context_length", uint64(1<<60)), "", "context length"},
		"context that is a text": {hubtest.Llama("a").Set("llama.context_length", "8192"), "", "context length"},
	} {
		data := test.file.Bytes()
		m, err := ggufDescribe(data, len(data))
		if test.cause == "" && (err != nil || m.Kind != test.kind) || test.cause != "" && (!errors.Is(err, errGGUF) || !strings.Contains(err.Error(), test.cause)) {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
}

func TestGGUFRefusesHostileHeaders(t *testing.T) {
	number := func(n uint64) *uint64 { return &n }
	tensor := func(change func(*hubtest.Tensor)) hubtest.File {
		f := hubtest.Llama("t")
		f.Tensors = []hubtest.Tensor{f.Tensors[0]}
		change(&f.Tensors[0])
		return f
	}
	raw := func(kind uint32, rest ...any) hubtest.Raw {
		var out bytes.Buffer
		_ = binary.Write(&out, binary.LittleEndian, kind)
		for _, v := range rest {
			_ = binary.Write(&out, binary.LittleEndian, v)
		}
		return out.Bytes()
	}
	claims := func(change func(*hubtest.File)) hubtest.File { f := hubtest.Llama("c"); change(&f); return f }
	for name, test := range map[string]struct {
		data  []byte
		cause string
	}{
		"empty":                  {nil, "ends inside"},
		"not GGUF":               {[]byte("<!DOCTYPE html><html>"), "does not start"},
		"version 1":              {claims(func(f *hubtest.File) { f.Version = 1 }).Bytes(), "version 1"},
		"big endian":             {claims(func(f *hubtest.File) { f.Version = 3 << 24 }).Bytes(), "big-endian"},
		"too many keys":          {claims(func(f *hubtest.File) { f.Keys = number(math.MaxUint64) }).Bytes(), "too many"},
		"too many tensors":       {claims(func(f *hubtest.File) { f.Count = number(1 << 40) }).Bytes(), "too many"},
		"fewer keys than stated": {claims(func(f *hubtest.File) { f.Keys, f.Tensors, f.Data = number(4000), nil, 0 }).Bytes(), ""},
		"repeated key":           {claims(func(f *hubtest.File) { f.Pairs = append(f.Pairs, f.Pairs[0]) }).Bytes(), "repeated"},
		"long key":               {hubtest.Llama("k").Set(strings.Repeat("k", 300), uint32(1)).Bytes(), "too long"},
		"huge text":              {hubtest.Llama("k").Set("x", raw(8, uint64(math.MaxUint64))).Bytes(), "too long"},
		"text past the limit":    {hubtest.Llama("k").Set("x", raw(8, uint64(ggufHeaderLimit))).Bytes(), "larger than"},
		"unknown value type":     {hubtest.Llama("k").Set("x", raw(99, uint64(1))).Bytes(), "unknown type"},
		"list of lists":          {hubtest.Llama("k").Set("x", raw(9, uint32(9), uint64(1))).Bytes(), "unsupported type"},
		"huge list":              {hubtest.Llama("k").Set("x", raw(9, uint32(10), uint64(math.MaxInt64))).Bytes(), "too long"},
		"list past the limit":    {hubtest.Llama("k").Set("x", raw(9, uint32(10), uint64(ggufHeaderLimit))).Bytes(), "larger than"},
		"huge list of texts":     {hubtest.Llama("k").Set("x", raw(9, uint32(8), uint64(ggufHeaderLimit))).Bytes(), ""},
		"invalid boolean":        {hubtest.Llama("k").Set("x", raw(7, uint8(7))).Bytes(), "neither"},
		"alignment of zero":      {hubtest.Llama("k").Set("general.alignment", uint32(0)).Bytes(), "alignment"},
		"odd alignment":          {hubtest.Llama("k").Set("general.alignment", uint32(48)).Bytes(), "alignment"},
		"five dimensions":        {tensor(func(t *hubtest.Tensor) { t.Dimensions = []uint64{1, 1, 1, 1, 1} }).Bytes(), "dimensions"},
		"dimension of zero":      {tensor(func(t *hubtest.Tensor) { t.Dimensions = []uint64{256, 0} }).Bytes(), "invalid size"},
		"product overflows":      {tensor(func(t *hubtest.Tensor) { t.Dimensions = []uint64{1 << 40, 1 << 40} }).Bytes(), "invalid size"},
		"dimension overflows":    {tensor(func(t *hubtest.Tensor) { t.Dimensions = []uint64{math.MaxUint64} }).Bytes(), "invalid size"},
		"removed weight format":  {tensor(func(t *hubtest.Tensor) { t.Type = 31 }).Bytes(), "weight format (31)"},
		"partial block":          {tensor(func(t *hubtest.Tensor) { t.Type, t.Dimensions = 12, []uint64{100, 1} }).Bytes(), "does not match"},
		"wrong offset":           {tensor(func(t *hubtest.Tensor) { t.Offset = number(1 << 50) }).Bytes(), "one after another"},
		"long tensor name":       {tensor(func(t *hubtest.Tensor) { t.Name = strings.Repeat("n", 64) }).Bytes(), "tensor name"},
		"no tensors":             {claims(func(f *hubtest.File) { f.Tensors = nil }).Bytes(), "no weights"},
	} {
		m, err := ggufDescribe(test.data, len(test.data))
		if !errors.Is(err, errGGUF) || !strings.Contains(err.Error(), test.cause) {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
}

func TestGGUFFindsACutOffFile(t *testing.T) {
	data := hubtest.Llama("cut").Bytes()
	if _, err := ggufDescribe(data, len(data)-1); !errors.Is(err, errGGUF) || !strings.Contains(err.Error(), "cut off") {
		t.Fatal(err)
	}
	// Every shorter header is refused too, without a panic.
	header := len(data) - hubtest.Llama("cut").Data
	for n := range header - 32 {
		if _, err := ggufDescribe(data[:n], len(data)); !errors.Is(err, errGGUF) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

func TestGGUFKeepsLittleInMemory(t *testing.T) {
	many := func(count int, value any) []byte {
		f := hubtest.Llama("m")
		for i := range count {
			f.Pairs = append(f.Pairs, hubtest.Pair{Key: fmt.Sprintf("x.%d", i), Value: value})
		}
		return f.Bytes()
	}
	for name, data := range map[string][]byte{
		"short lists": many(40, make([]bool, ggufMaxLayers)), // 8 KB each in memory, 1 KB in the file
		"texts":       many(600, strings.Repeat("\u00e9", 500)),
		"names":       many(2500, true),
	} {
		if _, err := ggufDescribe(data, len(data)); !errors.Is(err, errGGUF) || !strings.Contains(err.Error(), "far more than any known model") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A large real header: a list for each of 1,024 layers and 300 other values.
	data := hubtest.Llama("m").Set("x.list", make([]bool, ggufMaxLayers)).Bytes()
	if _, err := ggufDescribe(data, len(data)); err != nil {
		t.Error(err)
	}
	data = many(300, "a value")
	h, err := readGGUF(bytes.NewReader(data), int64(len(data)), ggufHeaderLimit)
	if err != nil || h.kept < 300*128 || h.kept > ggufMaxKept/2 {
		t.Errorf("%+v, %v", h, err)
	}
	// Text that is nearly all spaces must not hold on to them.
	data = hubtest.Llama("m").Set("x", strings.Repeat(" ", 1000)+"a").Bytes()
	if h, err = readGGUF(bytes.NewReader(data), int64(len(data)), ggufHeaderLimit); err != nil || h.texts["x"] != "a" {
		t.Errorf("%q, %v", h.texts["x"], err)
	}
	if _, err = readGGUF(bytes.NewReader(data), int64(len(data)), 600); !errors.Is(err, errGGUF) || !strings.Contains(err.Error(), "larger than") {
		t.Error("the limit is not used:", err)
	}
}

type brokenReader struct{ err error }

func (r brokenReader) Read([]byte) (int, error) { return 0, r.err }

func TestGGUFKeepsConnectionErrorsApart(t *testing.T) {
	data := hubtest.Llama("c").Bytes()
	cause := errors.New("connection reset")
	_, err := readGGUF(io.MultiReader(bytes.NewReader(data[:100]), brokenReader{cause}), int64(len(data)), ggufHeaderLimit)
	if !errors.Is(err, cause) || errors.Is(err, errGGUF) {
		t.Fatal(err)
	}
}

func FuzzGGUF(f *testing.F) {
	f.Add(hubtest.Llama("fuzz").Bytes())
	f.Add(hubtest.Llama("fuzz").Set("llama.attention.head_count_kv", []uint32{1, 2, 3, 4}).Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ggufDescribe(data, len(data))
		if err != nil {
			if !errors.Is(err, errGGUF) {
				t.Fatal(err)
			}
			return
		}
		if m.BytesPerToken < 1 || m.BytesPerToken > maxBytesPerToken || m.ContextLength < 1 || m.Parameters < 1 || m.ActivePercent < 0 || m.ActivePercent > 100 {
			t.Fatalf("%+v", m)
		}
	})
}
