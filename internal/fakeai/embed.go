package fakeai

import (
	"encoding/json"
	"hash/fnv"
	"math"
	"net/http"
	"slices"
	"strings"
)

func (s *Server) embeddings(w http.ResponseWriter, body []byte, f Failure) {
	var r struct {
		Model      string          `json:"model"`
		Input      json.RawMessage `json:"input"`
		Dimensions *int            `json:"dimensions"`
	}
	var input []string
	err := json.Unmarshal(body, &r)
	if err == nil {
		if err = json.Unmarshal(r.Input, &input); err != nil {
			input = make([]string, 1)
			err = json.Unmarshal(r.Input, &input[0])
		}
	}
	switch {
	case err != nil || len(input) == 0:
		fail(w, http.StatusBadRequest, "Field required")
		return
	case slices.Contains(chatModels, r.Model):
		fail(w, http.StatusNotFound, "route not found")
		return
	case !slices.Contains(embedModels, r.Model):
		fail(w, http.StatusUnauthorized, "inference error: Unauthorized - unauthorized")
		return
	case r.Dimensions != nil:
		fail(w, http.StatusBadRequest, "does not support Matryoshka embeddings")
		return
	}
	if f.Garbage {
		writeJSON(w, map[string]any{"object": "nonsense"})
		return
	}
	type item struct {
		Object    string    `json:"object"`
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	data := make([]item, len(input))
	used := 0
	for i, text := range input {
		if len(words(text)) > 8192 {
			fail(w, http.StatusBadRequest, "input is longer than max_model_len=8192")
			return
		}
		used += tokens(text)
		// Backwards on purpose: only the index tells which text it is.
		data[len(input)-1-i] = item{"embedding", i, vector(text)}
	}
	if f.Cut {
		data = data[1:]
	}
	writeJSON(w, map[string]any{"object": "list", "model": r.Model, "data": data,
		"usage": map[string]int{"prompt_tokens": used, "total_tokens": used}})
}

// vector hashes the words of a text, and the topic it is about, so that texts
// about the same thing are close to each other, also across the languages.
func vector(text string) []float32 {
	v := make([]float64, dims)
	add := func(feature string, weight float64) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feature))
		sum := h.Sum64()
		if sum>>63 == 1 {
			weight = -weight
		}
		v[sum%dims] += weight
	}
	count := map[string]float64{}
	for _, w := range words(text) {
		if !german[w] && !english[w] {
			count[stem(w)]++
		}
	}
	for w, n := range count {
		add(w, 1+math.Log(n))
	}
	for _, t := range topics {
		if n := len(t.words.FindAllStringIndex(text, -1)); n > 0 {
			add("topic:"+t.key, 2*(1+math.Log(float64(n))))
		}
	}
	for _, k := range kinds {
		if k.words.MatchString(text) {
			add("kind:"+k.key, 1)
		}
	}
	length := 0.0
	for _, x := range v {
		length += x * x
	}
	out := make([]float32, dims)
	if length == 0 {
		out[0] = 1
		return out
	}
	for i, x := range v {
		out[i] = float32(x / math.Sqrt(length))
	}
	return out
}

var umlauts = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "ß", "ss")

// stem cuts common endings, very roughly.
func stem(w string) string {
	w = umlauts.Replace(w)
	for _, end := range []string{"ungen", "ern", "en", "er", "es", "em", "ing", "e", "n", "s"} {
		if len(w)-len(end) >= 4 && strings.HasSuffix(w, end) {
			return strings.TrimSuffix(w, end)
		}
	}
	return w
}

func tokens(text string) int { return len(text)/4 + 1 }
