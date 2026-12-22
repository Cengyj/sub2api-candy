//go:build unit

package candy

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// enumerateDraws checks the actual six counts independently of Solve.
// For random tables skip only already-paired draws, since adding any number
// of watermelon candies cannot break an existing pair.
func enumerateDraws(n Numbers, exhaustive bool) (best int, choices [][2]int, blind, examined int) {
	var canFail [43][43]bool // Each shape has at most 3 * 14 candies.
	for ca := 0; ca <= n[0]; ca++ {
		for cp := 0; cp <= n[1]; cp++ {
			for sa := 0; sa <= n[3]; sa++ {
				for sp := 0; sp <= n[4]; sp++ {
					paired := (ca > 0 && sp > 0) || (cp > 0 && sa > 0)
					if paired && !exhaustive {
						continue
					}
					for cw := 0; cw <= n[2]; cw++ {
						for sw := 0; sw <= n[5]; sw++ {
							examined++
							if paired {
								continue
							}
							circles, stars := ca+cp+cw, sa+sp+sw
							canFail[circles][stars] = true
							blind = max(blind, circles+stars+1)
						}
					}
				}
			}
		}
	}
	best = math.MaxInt
	for c := 0; c <= n[0]+n[1]+n[2]; c++ {
		for s := 0; s <= n[3]+n[4]+n[5]; s++ {
			if canFail[c][s] || c+s > best {
				continue
			}
			if c+s < best {
				best, choices = c+s, nil
			}
			choices = append(choices, [2]int{c, s})
		}
	}
	return best, choices, blind, examined
}

// After drawing C+1 and F+1, the extra draws must force both flavors,
// either within one shape or one flavor per shape.
func closedForm(n Numbers) int {
	a, b, c, d, e, f := n[0], n[1], n[2], n[3], n[4], n[5]
	return c + f + 2 + min(max(a, b), max(d, e), a+e, b+d)
}

func TestFixedAndBlindDraw(t *testing.T) {
	n := Fixed()
	if n != (Numbers{7, 9, 8, 7, 6, 4}) {
		t.Fatalf("fixed numbers: %v", n)
	}
	best, choices, blind, examined := enumerateDraws(n, true)
	if examined != 201600 || best != 21 || best != closedForm(n) || !slices.Equal(choices, [][2]int{{9, 12}}) || blind != 29 {
		t.Fatalf("enumeration: examined=%d best=%d choices=%v blind=%d closed=%d", examined, best, choices, blind, closedForm(n))
	}
	t.Logf("examined=%d best=%d choices=%v blind=%d", examined, best, choices, blind)
	if total, c, s := Solve(n); total != 21 || c != 9 || s != 12 {
		t.Fatalf("Solve(%v) = %d (%d + %d)", n, total, c, s)
	}
}

func TestSolveSymmetricTiesAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		n       Numbers
		want    int
		choices [][2]int
	}{
		{Numbers{3, 3, 3, 3, 3, 3}, 11, [][2]int{{4, 7}, {7, 4}}},
		{Numbers{14, 14, 14, 14, 14, 14}, 44, [][2]int{{15, 29}, {29, 15}}},
		{Numbers{3, 14, 3, 14, 3, 3}, 14, [][2]int{{7, 7}}},
		{Numbers{3, 14, 3, 3, 14, 3}, 22, [][2]int{{4, 18}, {18, 4}}},
		{Numbers{14, 3, 14, 14, 3, 14}, 44, [][2]int{{15, 29}, {29, 15}}},
	} {
		n := tc.n
		best, choices, _, _ := enumerateDraws(n, true)
		if best != tc.want || best != closedForm(n) || !slices.Equal(choices, tc.choices) {
			t.Fatalf("enumeration(%v) = %d %v, closed=%d, want %d %v", n, best, choices, closedForm(n), tc.want, tc.choices)
		}
		total, c, s := Solve(n)
		// Allocation is part of stored evidence. Preserve the first minimum
		// even when several draws have the same total.
		if best != total || c+s != total || len(choices) == 0 || choices[0] != [2]int{c, s} {
			t.Fatalf("Solve(%v) = %d (%d + %d), want %d from %v", n, total, c, s, best, choices)
		}
	}
}

func solverMismatch(n Numbers) bool {
	best, choices, _, _ := enumerateDraws(n, false)
	total, c, s := Solve(n)
	return closedForm(n) != best || best != total || c+s != total || len(choices) == 0 || choices[0] != [2]int{c, s}
}

// Reduce each cell as far as possible while keeping a failing table.
func shrinkMismatch(n Numbers) Numbers {
	for {
		before := n
		for i := range n {
			for v := 3; v < n[i]; v++ {
				smaller := n
				smaller[i] = v
				if solverMismatch(smaller) {
					n = smaller
					break
				}
			}
		}
		if n == before {
			return n
		}
	}
}

func TestRandomVariantsAgainstEnumeration(t *testing.T) {
	seed := [32]byte{0x72, 0x50, 0x82, 0x06}
	source := rand.NewChaCha8(seed)
	used := map[Numbers]bool{Fixed(): true}
	const trials = 2048
	t.Logf("seed=%x distinct variants=%d", seed, trials)
	for i := range trials {
		n, err := Random(source, used)
		if err != nil || used[n] {
			t.Fatalf("seed=%x variant %d: numbers=%v duplicate=%t err=%v", seed, i, n, used[n], err)
		}
		used[n] = true
		for _, count := range n {
			if count < 3 || count > 14 {
				t.Fatalf("seed=%x variant %d: out of range %v", seed, i, n)
			}
		}
		if solverMismatch(n) {
			shrunk := shrinkMismatch(n)
			best, choices, _, _ := enumerateDraws(shrunk, true)
			total, c, s := Solve(shrunk)
			t.Fatalf("seed=%x variant %d: %v shrunk to %v: Solve=%d (%d + %d), closed=%d, want %d from %v", seed, i, n, shrunk, total, c, s, closedForm(shrunk), best, choices)
		}
	}
}

func TestRandomRetriesDuplicatesAndAcceptsEqualAnswers(t *testing.T) {
	// The second table interchanges shapes, preserving the minimum, 21.
	source := bytes.NewReader([]byte{4, 6, 5, 4, 3, 1, 4, 3, 1, 4, 6, 5})
	used := map[Numbers]bool{Fixed(): true}
	got, err := Random(source, used)
	if err != nil || got != (Numbers{7, 6, 4, 7, 9, 8}) || closedForm(got) != 21 {
		t.Fatalf("random after duplicate: %v, %v", got, err)
	}
	if len(used) != 1 || !used[Fixed()] {
		t.Fatal("the caller owns the set of persisted questions")
	}
	got, err = Random(bytes.NewReader([]byte{0, 11, 12, 23, 240, 251}), nil)
	if err != nil || got != (Numbers{3, 14, 3, 14, 3, 14}) {
		t.Fatalf("random extremes: %v, %v", got, err)
	}
}

func TestRandomShortReadsAndUniformBytes(t *testing.T) {
	// An incomplete final bucket would favor the lowest four counts.
	var frequencies [12]int
	for b := range 252 {
		source := iotest.OneByteReader(bytes.NewReader([]byte{252, 253, 254, 255, byte(b), 1, 2, 3, 4, 5}))
		n, err := Random(source, nil)
		if err != nil || n != (Numbers{3 + b%12, 4, 5, 6, 7, 8}) {
			t.Fatalf("byte %d: %v, %v", b, n, err)
		}
		frequencies[n[0]-3]++
	}
	for i, count := range frequencies {
		if count != 21 {
			t.Fatalf("value %d sampled %d times, want 21", i+3, count)
		}
	}
}

type brokenSource struct {
	count int
	err   error
}

func (src brokenSource) Read(p []byte) (int, error) {
	clear(p)
	return src.count, src.err
}

func TestRandomRejectsSourceFailure(t *testing.T) {
	for _, src := range []io.Reader{
		iotest.ErrReader(io.ErrUnexpectedEOF),
		io.MultiReader(bytes.NewReader([]byte{0, 1, 2}), iotest.ErrReader(io.ErrUnexpectedEOF)),
		brokenSource{count: 6, err: io.ErrUnexpectedEOF},
	} {
		n, err := Random(src, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) || n != (Numbers{}) {
			t.Fatalf("question returned on random source failure: %v, %v", n, err)
		}
	}
	for _, count := range []int{-1, 7} {
		if _, err := Random(brokenSource{count: count}, nil); err == nil {
			t.Fatalf("invalid random read count %d accepted", count)
		}
	}
}

func TestRandomSourceErrorsAndBoundedRetries(t *testing.T) {
	if _, err := Random(nil, nil); err == nil {
		t.Fatal("nil source accepted")
	}
	if _, err := Random(bytes.NewReader(nil), nil); !errors.Is(err, io.EOF) {
		t.Fatalf("empty source: %v", err)
	}
	if _, err := Random(iotest.ErrReader(nil), nil); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("stalled source: %v", err)
	}
	for _, b := range []byte{0, 255} {
		source := bytes.NewReader(bytes.Repeat([]byte{b}, 4096))
		if _, err := Random(source, map[Numbers]bool{{3, 3, 3, 3, 3, 3}: true}); err == nil || source.Len() == 0 {
			t.Fatalf("unbounded or invalid draw from repeated byte %d: %v", b, err)
		}
	}
}

func TestPromptContainsOnlyQuestion(t *testing.T) {
	if Version != "candy-v1" {
		t.Fatalf("review prompt fixtures for %q", Version)
	}
	want := "袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 7、9、8 颗，五角星形分别有 7、6、4 颗。你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。"
	if got := Prompt(Fixed()); got != want {
		t.Fatalf("unexpected fixed prompt: %q", got)
	}
	want = strings.NewReplacer("7、9、8", "3、4、5", "7、6、4", "12、13、14").Replace(want)
	if got := Prompt(Numbers{3, 4, 5, 12, 13, 14}); got != want {
		t.Fatalf("unexpected random prompt: %q", got)
	}
}

func TestGradeOnlyUsesStrictFinalAnswer(t *testing.T) {
	for _, tc := range []struct {
		text     string
		expected int
		verdict  string
		answer   int64
	}{
		{"FINAL_ANSWER: 21", 21, "correct", 21},
		{"  推导 29\r\n\tFINAL_ANSWER:\t21  \r\n \r\n", 21, "correct", 21},
		{"正文提到 21\nFINAL_ANSWER: 29", 21, "incorrect", 29},
		{"FINAL_ANSWER: 0", 21, "incorrect", 0},
		{"FINAL_ANSWER:21", 11, "incorrect", 21},
		{"FINAL_ANSWER: 11", 11, "correct", 11},
		{"\tFINAL_ANSWER:21\t\n \t\r\n\n\t ", 21, "correct", 21},
		{"推导中含数字 29\r\n \tFINAL_ANSWER:21\t  ", 21, "correct", 21},
		{"FINAL_ANSWER: 9007199254740993", 21, "incorrect", 9007199254740993},
		{"FINAL_ANSWER: 9223372036854775807", 21, "incorrect", math.MaxInt64},
	} {
		got, answer := Grade(tc.text, tc.expected)
		if got != tc.verdict || answer == nil || *answer != tc.answer {
			t.Errorf("Grade(%q, %d) = %s %v, want %s %d", tc.text, tc.expected, got, answer, tc.verdict, tc.answer)
		}
	}
}

func TestGradeRejectsInvalidAnswers(t *testing.T) {
	for _, text := range []string{
		"", "21", "答案 FINAL_ANSWER: 21", "final_answer: 21", "FINAL_ANSWER：21", "FINAL_ANSWER:",
		"21 不对，答案是 29。", "FINAL_ANSWER: 21 因为 ...", "FINAL_ANSWER: ٢١",
		"\u3000FINAL_ANSWER: 21", "FINAL_ANSWER: 21\u3000", "FINAL_ANSWER: 21\r\n\u3000",
		"\u00a0FINAL_ANSWER: 21", "FINAL_ANSWER:\u00a021", "FINAL_ANSWER: 21\u00a0",
		"\rFINAL_ANSWER: 21", "FINAL_ANSWER: 21\r", "FINAL_ANSWER: 21\r\r\n",
		"说明\rFINAL_ANSWER: 21", "说明\r\r\nFINAL_ANSWER: 21", "FINAL_ANSWER: 21\n \r",
		"FINAL_ANSWER: 21\v", "FINAL_ANSWER: 21\f", "FINAL_ANSWER: 21\u2028",
		"FINAL_ANSWER: 21\n有解释", "FINAL_ANSWER: 21\r\n---", "FINAL_ANSWER:\n21",
		"FINAL_ANSWER: 21\nFINAL_ANSWER: 21", "重复 FINAL_ANSWER: 29\r\nFINAL_ANSWER: 21",
		"FINAL_ANSWER: 21 29", "FINAL_ANSWER: 21/29", "FINAL_ANSWER: 21 颗", "FINAL_ANSWER: 21。",
		"FINAL_ANSWER: -1", "FINAL_ANSWER: +21", "FINAL_ANSWER: 021", "FINAL_ANSWER: 00",
		"FINAL_ANSWER: 21.0", "FINAL_ANSWER: 21e0", "FINAL_ANSWER: ２１", "FINAL_ANSWER: 21\x00",
		"FINAL_ANSWER: 9223372036854775808", "FINAL_ANSWER: " + strings.Repeat("9", 8192),
	} {
		if got, answer := Grade(text, 21); got != "ungradable" || answer != nil {
			t.Errorf("Grade(%.80q) = %s %v, want ungradable with nil answer", text, got, answer)
		}
	}
}

func BenchmarkSolve(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    Numbers
	}{
		{"fixed", Fixed()},
		{"maximum", Numbers{14, 14, 14, 14, 14, 14}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Solve(tc.n)
			}
		})
	}
}

func BenchmarkGrade(b *testing.B) {
	const final = "FINAL_ANSWER: 21"
	for _, tc := range []struct {
		name, output string
	}{
		{"short", final},
		{"32KiB", strings.Repeat("a", (32<<10)-len(final)-1) + "\n" + final},
		{"32KiB-blank-lines", final + strings.Repeat("\r\n", ((32<<10)-len(final))/2)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.output)))
			for b.Loop() {
				Grade(tc.output, 21)
			}
		})
	}
}
