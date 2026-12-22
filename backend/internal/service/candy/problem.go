// Package candy generates and scores shape-selectable candy problems inspired by
// haowang02/codex-candy-eval and Wei-Shaw/sub2api PRs #7250 and #8206.
package candy

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Version identifies the question wording, number order and scoring rules.
const Version = "candy-v1"

// Numbers lists apple, peach and watermelon counts for circles, then stars.
type Numbers [6]int

func Fixed() Numbers {
	return Numbers{7, 9, 8, 7, 6, 4}
}

// Random samples each cell independently, rejecting tables already drawn for
// this report. It does not mutate used. Production callers pass rand.Reader.
func Random(source io.Reader, used map[Numbers]bool) (Numbers, error) {
	if source == nil {
		return Numbers{}, errors.New("candy: missing random source")
	}
	var n Numbers
	var raw [len(n)]byte
	i := 0
	// Bound retries even for a source that repeats the same invalid bytes.
	for range 64 {
		remaining := raw[:len(n)-i]
		count, err := source.Read(remaining)
		// Fail closed even if a failing read also supplied the final bytes.
		if err != nil {
			return Numbers{}, fmt.Errorf("candy: read random counts: %w", err)
		}
		if count == 0 {
			return Numbers{}, io.ErrNoProgress
		}
		if count < 0 || count > len(remaining) {
			return Numbers{}, errors.New("candy: invalid random read count")
		}
		for _, b := range raw[:count] {
			if b >= 252 { // 252 is the largest multiple of 12 below 256.
				continue
			}
			n[i] = 3 + int(b)%12
			i++
			if i == len(n) {
				if !used[n] {
					return n, nil
				}
				i = 0
			}
		}
	}
	return Numbers{}, errors.New("candy: could not sample a new question")
}

func Prompt(n Numbers) string {
	return fmt.Sprintf("袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 %d、%d、%d 颗，五角星形分别有 %d、%d、%d 颗。"+
		"你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。"+
		"最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？"+
		"请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。",
		n[0], n[1], n[2], n[3], n[4], n[5])
}

// Solve returns the first minimum allocation in ascending circle order.
// Each shape must exceed its watermelon count. For a given circle count,
// stars must also force every target flavor the circles might miss. The
// required stars can drop only just past cp+cw or ca+cw, so no other
// circle count can improve the sum.
func Solve(n Numbers) (total, circles, stars int) {
	ca, cp, cw := n[0], n[1], n[2]
	sa, sp, sw := n[3], n[4], n[5]
	maxCircles, maxStars := ca+cp+cw, sa+sp+sw
	total = maxCircles + maxStars + 1
	for _, c := range [...]int{max(0, cw+1), max(0, cw+min(ca, cp)+1), max(0, cw+max(ca, cp)+1)} {
		s := max(0, sw+1)
		if c <= cp+cw {
			s = max(s, sp+sw+1)
		}
		if c <= ca+cw {
			s = max(s, sa+sw+1)
		}
		if c > cw && s > sw && c <= maxCircles && s <= maxStars && c+s < total {
			total, circles, stars = c+s, c, s
		}
	}
	return total, circles, stars
}

const marker = "FINAL_ANSWER:"

var finalLine = regexp.MustCompile("^[ \t]*" + marker + "[ \t]*(0|[1-9][0-9]*)[ \t]*$")

// Grade checks only a completed response's final number. Transport failures
// and incomplete output must be handled by the caller before scoring.
func Grade(output string, expected int) (verdict string, answer *int64) {
	if strings.Count(output, marker) != 1 {
		return "ungradable", nil
	}
	// Preserve all whitespace except LF/CRLF delimiters and blank lines
	// containing only ASCII spaces and tabs. Never normalize a bare CR.
	var last string
	for line := range strings.Lines(output) {
		if text, ok := strings.CutSuffix(line, "\n"); ok {
			line = strings.TrimSuffix(text, "\r")
		}
		if strings.ContainsRune(line, '\r') {
			return "ungradable", nil
		}
		if strings.Trim(line, " \t") != "" {
			last = line
		}
	}
	match := finalLine.FindStringSubmatch(last)
	if match == nil {
		return "ungradable", nil
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return "ungradable", nil
	}
	if value == int64(expected) {
		return "correct", &value
	}
	return "incorrect", &value
}
