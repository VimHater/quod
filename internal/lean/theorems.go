package lean

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// TheoremIndex finds library theorems by what they are about: the constants
// in their statements. It is built from the output of
// #harness_dump_theorems (see lean_env/Harness/Concepts.lean).
type TheoremIndex struct {
	consts   map[string]int32
	weight   []float64 // per constant: 0 if common, larger the rarer it is
	mentions [][]int32 // per constant: the theorems that mention it
	theorems []theorem
}

type theorem struct {
	name       string
	lower      string
	conclusion []int32
	hypotheses []int32
}

// LoadTheorems returns the index for cfg from the cache in dir, or builds
// it by running Lean (a minute or two with Mathlib).
func LoadTheorems(ctx context.Context, cfg Config, dir string) (x *TheoremIndex, cached bool, err error) {
	path := theoremsCachePath(cfg, dir)
	if x, err := readTheoremFile(path); err == nil {
		return x, true, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	tmp := path + ".tmp"
	defer os.Remove(tmp)
	if _, err := dump(ctx, cfg, "#harness_dump_theorems", reTheoremsOK, tmp); err != nil {
		return nil, false, err
	}
	if x, err = readTheoremFile(tmp); err != nil {
		return nil, false, err
	}
	return x, false, os.Rename(tmp, path)
}

var reTheoremsOK = regexp.MustCompile(`HARNESS_THEOREMS_OK (\d+)`)

func theoremsCachePath(cfg Config, dir string) string {
	cfg = cfg.withDefaults()
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", cfg.ProjectDir, strings.Join(cfg.Imports, ","))
	for _, f := range []string{"lean-toolchain", "lake-manifest.json", "Harness/Concepts.lean"} {
		b, _ := os.ReadFile(filepath.Join(cfg.ProjectDir, f))
		h.Write(b)
	}
	return filepath.Join(dir, "theorems-"+hex.EncodeToString(h.Sum(nil))[:16]+".txt")
}

func readTheoremFile(path string) (*TheoremIndex, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadTheorems(f)
}

// ReadTheorems reads the output of #harness_dump_theorems.
func ReadTheorems(r io.Reader) (*TheoremIndex, error) {
	x := &TheoremIndex{consts: map[string]int32{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() && sc.Text() != "" {
		x.consts[sc.Text()] = int32(len(x.consts))
	}
	n := len(x.consts)
	x.mentions = make([][]int32, n)
	ids := func(s string) ([]int32, error) {
		var out []int32
		for f := range strings.FieldsSeq(s) {
			i, err := strconv.Atoi(f)
			if err != nil || i < 0 || i >= n {
				return nil, fmt.Errorf("theorem index: bad constant number %q", f)
			}
			out = append(out, int32(i))
		}
		return out, nil
	}
	for sc.Scan() {
		p := strings.Split(sc.Text(), "\t")
		if len(p) != 3 {
			return nil, fmt.Errorf("theorem index: bad line %.80q", sc.Text())
		}
		if reGenerated.MatchString(p[0]) {
			continue
		}
		c, err1 := ids(p[1])
		h, err2 := ids(p[2])
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		for _, i := range slices.Concat(c, h) {
			x.mentions[i] = append(x.mentions[i], int32(len(x.theorems)))
		}
		x.theorems = append(x.theorems, theorem{name: p[0], lower: strings.ToLower(p[0]), conclusion: c, hypotheses: h})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(x.theorems) == 0 {
		return nil, errors.New("theorem index: no theorems")
	}
	x.weight = make([]float64, n)
	for i, m := range x.mentions {
		x.weight[i] = max(0, math.Log(float64(len(x.theorems))/float64(max(1, len(m))))-commonConst)
	}
	return x, nil
}

// commonConst makes constants in more than about a fifth of all theorems
// (Eq, Nat, ...) count nothing.
const commonConst = 1.5

// Len is the number of theorems.
func (x *TheoremIndex) Len() int { return len(x.theorems) }

// theoremAliases: Mathlib states inequalities with ≤ and <.
var theoremAliases = map[string]string{"GE.ge": "LE.le", "GT.gt": "LT.lt"}

// About returns up to k theorems about all or most of consts, best first,
// and which of consts do not exist. Theorems that share several rare
// constants with the query, have them in the conclusion, mention little
// else and have words in their name come first.
func (x *TheoremIndex) About(consts, words []string, k int) (names, unknown []string) {
	query := map[int32]bool{}
	var all float64
	for _, c := range consts {
		if a, ok := theoremAliases[c]; ok {
			c = a
		}
		i, ok := x.consts[c]
		switch {
		case !ok:
			unknown = append(unknown, c)
		case !query[i]:
			query[i] = true
			all += x.weight[i]
		}
	}
	shared := map[int32]bool{}
	for i := range query {
		if x.weight[i] > 0 {
			for _, t := range x.mentions[i] {
				shared[t] = true
			}
		}
	}
	type hit struct {
		name  string
		score float64
	}
	var hits []hit
	for t := range shared {
		th := &x.theorems[t]
		var common, value, other float64
		add := func(ids []int32, worth float64) {
			for _, i := range ids {
				if query[i] {
					common += x.weight[i]
					value += x.weight[i] * worth
				} else {
					other += x.weight[i]
				}
			}
		}
		add(th.conclusion, 1)
		add(th.hypotheses, 0.7)
		// common/all once more: one of two rare constants is not half as good.
		s := value / (all + 0.35*other) * math.Sqrt(common/all)
		if len(words) > 0 {
			n := 0
			for _, w := range words {
				if strings.Contains(th.lower, strings.ToLower(w)) {
					n++
				}
			}
			s += 0.25 * float64(n) / float64(len(words))
		}
		hits = append(hits, hit{th.name, s - 0.001*float64(len(th.name))})
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.name, b.name))
	})
	for _, h := range hits[:min(k, len(hits))] {
		names = append(names, h.name)
	}
	return names, unknown
}
