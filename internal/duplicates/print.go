package duplicates

import (
	"hash/fnv"
	"slices"
	"strconv"
)

const (
	bands      = 24
	rows       = 3 // of a band: documents that share 40% of their pairs of words meet in most cases, others hardly ever
	minPairs   = 8
	maxNumbers = 100
	// printVersion is raised when prints are made in another way.
	printVersion = 2
)

// Print is what a document is found by. Bands are equal for documents that have
// many pairs of words in common, whatever the numbers are, so a misread digit
// does no harm. Numbers put the copy before all other bills of the sender.
type Print struct {
	Bands   []int64
	Numbers []int64
}

func hash(parts ...string) uint64 {
	h := fnv.New64a()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return h.Sum64()
}

// mix makes one hash function out of each seed.
func mix(h, seed uint64) uint64 {
	h ^= seed * 0x9e3779b97f4a7c15
	h = (h ^ h>>30) * 0xbf58476d1ce4e5b9
	h = (h ^ h>>27) * 0x94d049bb133111eb
	return h ^ h>>31
}

// Fingerprint returns nothing for a document that has too little text.
func Fingerprint(texts []string) (p Print) {
	t := read(texts)
	var least [bands * rows]uint64
	for i := range least {
		least[i] = ^uint64(0)
	}
	pairs, last := map[uint64]bool{}, ""
	for _, x := range t.tokens {
		if x.identifies() && len(p.Numbers) < maxNumbers {
			p.Numbers = append(p.Numbers, int64(hash(x.key)>>1))
		}
		if x.class != plain && x.class != telling || len(x.key) < 3 {
			continue
		}
		if last != "" {
			pairs[hash(last, x.key)] = true
		}
		last = x.key
	}
	if len(pairs) < minPairs || len(p.Numbers) == 0 {
		return Print{}
	}
	for h := range pairs {
		for i := range least {
			least[i] = min(least[i], mix(h, uint64(i)+1))
		}
	}
	for b := range bands {
		key := []string{strconv.Itoa(b)}
		for _, v := range least[b*rows : (b+1)*rows] {
			key = append(key, strconv.FormatUint(v, 36))
		}
		p.Bands = append(p.Bands, int64(hash(key...)>>1))
	}
	slices.Sort(p.Numbers)
	p.Numbers = slices.Compact(p.Numbers)
	return p
}
