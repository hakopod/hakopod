// Package hubtest is a small stand-in for huggingface.co and builds tiny GGUF
// files for it. Only tests use it.
package hubtest

import (
	"bytes"
	"encoding/binary"
)

type Pair struct {
	Key   string
	Value any
}

type Tensor struct {
	Name       string
	Dimensions []uint64
	Type       uint32
	Offset     *uint64 // the right one when nil
}

// File describes a GGUF file. Version is 3 when 0.
type File struct {
	Version uint32
	Pairs   []Pair
	Tensors []Tensor
	Keys    *uint64 // claimed instead of the real count
	Count   *uint64
	Data    int // bytes of tensor data
}

func text(out *bytes.Buffer, s string) {
	_ = binary.Write(out, binary.LittleEndian, uint64(len(s)))
	out.WriteString(s)
}

func value(out *bytes.Buffer, v any, array bool) {
	put := func(kind uint32, data any) {
		if !array {
			_ = binary.Write(out, binary.LittleEndian, kind)
		}
		if s, ok := data.(string); ok {
			text(out, s)
			return
		}
		_ = binary.Write(out, binary.LittleEndian, data)
	}
	list := func(kind uint32, count int) {
		_ = binary.Write(out, binary.LittleEndian, uint32(9))
		_ = binary.Write(out, binary.LittleEndian, kind)
		_ = binary.Write(out, binary.LittleEndian, uint64(count))
	}
	switch v := v.(type) {
	case uint16:
		put(2, v)
	case uint32:
		put(4, v)
	case int32:
		put(5, v)
	case float32:
		put(6, v)
	case bool:
		put(7, v)
	case string:
		put(8, v)
	case uint64:
		put(10, v)
	case int64:
		put(11, v)
	case []string:
		list(8, len(v))
		for _, s := range v {
			text(out, s)
		}
	case []uint32:
		list(4, len(v))
		_ = binary.Write(out, binary.LittleEndian, v)
	case []bool:
		list(7, len(v))
		_ = binary.Write(out, binary.LittleEndian, v)
	case Raw:
		out.Write(v)
	default:
		panic("hubtest: unsupported value")
	}
}

// Raw is written as it is, after the key: a type and whatever follows.
type Raw []byte

func (f File) Bytes() []byte {
	var out bytes.Buffer
	out.WriteString("GGUF")
	version, keys, count := f.Version, uint64(len(f.Pairs)), uint64(len(f.Tensors))
	if version == 0 {
		version = 3
	}
	if f.Keys != nil {
		keys = *f.Keys
	}
	if f.Count != nil {
		count = *f.Count
	}
	_ = binary.Write(&out, binary.LittleEndian, version)
	_ = binary.Write(&out, binary.LittleEndian, count)
	_ = binary.Write(&out, binary.LittleEndian, keys)
	for _, pair := range f.Pairs {
		text(&out, pair.Key)
		value(&out, pair.Value, false)
	}
	next := uint64(0)
	for _, t := range f.Tensors {
		text(&out, t.Name)
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(t.Dimensions)))
		_ = binary.Write(&out, binary.LittleEndian, t.Dimensions)
		_ = binary.Write(&out, binary.LittleEndian, t.Type)
		offset := next
		if t.Offset != nil {
			offset = *t.Offset
		}
		_ = binary.Write(&out, binary.LittleEndian, offset)
		size := uint64(4)
		for _, n := range t.Dimensions {
			size *= n
		}
		next += (size + 31) / 32 * 32
	}
	for out.Len()%32 != 0 {
		out.WriteByte(0)
	}
	for i := range f.Data {
		out.WriteByte(byte(i * 7))
	}
	return out.Bytes()
}

// Llama is a tiny chat model of the llama architecture with one tensor of F32
// values. seed makes files differ.
func Llama(seed string) File {
	return File{
		Pairs: []Pair{
			{"general.architecture", "llama"}, {"general.type", "model"}, {"general.name", "Tiny " + seed},
			{"llama.block_count", uint32(4)}, {"llama.context_length", uint32(8192)}, {"llama.embedding_length", uint32(256)},
			{"llama.attention.head_count", uint32(4)}, {"llama.attention.head_count_kv", uint32(2)},
			{"llama.rope.freq_base", float32(10000)},
			{"tokenizer.ggml.model", "gpt2"}, {"tokenizer.ggml.tokens", []string{"a", "b", "hello"}},
			{"tokenizer.chat_template", "{{ messages }}"},
		},
		Tensors: []Tensor{{Name: "token_embd.weight", Dimensions: []uint64{256, 16}}},
		Data:    256 * 16 * 4,
	}
}

// Set replaces or adds a value and returns the changed copy.
func (f File) Set(key string, v any) File {
	pairs := []Pair{}
	found := false
	for _, p := range f.Pairs {
		if p.Key == key {
			p.Value, found = v, true
		}
		pairs = append(pairs, p)
	}
	if !found {
		pairs = append(pairs, Pair{key, v})
	}
	f.Pairs = pairs
	return f
}

// Without removes a value and returns the changed copy.
func (f File) Without(key string) File {
	pairs := []Pair{}
	for _, p := range f.Pairs {
		if p.Key != key {
			pairs = append(pairs, p)
		}
	}
	f.Pairs = pairs
	return f
}
