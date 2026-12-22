package candy

import (
	"context"
	"errors"
	"slices"
	"time"
)

const MaxRounds = 20

type Model struct {
	UpstreamModel string   `json:"upstream_model"`
	ID            string   `json:"id"`
	Efforts       []string `json:"efforts"`
	// Display hints only. Authorization always checks the selected ID and effort.
	Source        string `json:"source,omitempty"`
	DefaultEffort string `json:"default_effort,omitempty"`
}

type Options struct {
	Models            []Model `json:"models"`
	UnavailableReason string  `json:"unavailable_reason,omitempty"`
}

// ValidEffort checks the wire vocabulary only. Each dispatch must also
// check the selected account's current model capabilities.
func ValidEffort(effort string) bool {
	switch effort {
	case "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// Check is shared by report creation and every dispatch. A missing model or
// unsupported effort must never silently fall back to an upstream default.
func (o Options) Check(model, effort string) string {
	if o.UnavailableReason != "" {
		return o.UnavailableReason
	}
	for _, m := range o.Models {
		if m.ID == model {
			if !ValidEffort(effort) || !slices.Contains(m.Efforts, effort) {
				return "unsupported_effort"
			}
			return ""
		}
	}
	return "unsupported_model"
}

type Stats struct {
	DispatchUncertain int      `json:"dispatch_uncertain"`
	Calls             int      `json:"calls"`
	Completed         int      `json:"completed"`
	Scored            int      `json:"scored"`
	Correct           int      `json:"correct"`
	Incorrect         int      `json:"incorrect"`
	Ungradable        int      `json:"ungradable"`
	Failed            int      `json:"failed"`
	Cancelled         int      `json:"cancelled"`
	Accuracy          *float64 `json:"accuracy"`
}

type Round struct {
	DispatchUncertain bool       `json:"dispatch_uncertain"`
	Number            int        `json:"number"`
	Kind              string     `json:"kind"`
	Numbers           Numbers    `json:"numbers"`
	Version           string     `json:"version"`
	Prompt            string     `json:"prompt"`
	Status            string     `json:"status"`
	Called            bool       `json:"called"`
	Expected          int        `json:"expected"`
	Circles           int        `json:"circles"`
	Stars             int        `json:"stars"`
	Answer            *string    `json:"answer"`
	Output            string     `json:"output"`
	ErrorCode         string     `json:"error_code,omitempty"`
	RateLimit         *RateLimit `json:"rate_limit,omitempty"`
	Model             string     `json:"model,omitempty"`
	Effort            string     `json:"effort,omitempty"`
	ElapsedMS         *int64     `json:"elapsed_ms,omitempty"`
	InputTokens       *int64     `json:"input_tokens,omitempty"`
	OutputTokens      *int64     `json:"output_tokens,omitempty"`
	ReasoningTokens   *int64     `json:"reasoning_tokens,omitempty"`
}

type Report struct {
	UpstreamModel string    `json:"upstream_model"`
	ID            string    `json:"id"`
	AccountID     int64     `json:"account_id"`
	AdminID       int64     `json:"-"`
	Model         string    `json:"model"`
	Effort        string    `json:"effort"`
	Mode          string    `json:"mode"`
	Planned       int       `json:"planned"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Stats         Stats     `json:"stats"`
	Fixed         Stats     `json:"fixed"`
	Random        Stats     `json:"random"`
	Rounds        []Round   `json:"rounds,omitempty"`
}

// Key binds all report operations, including exports, to an authenticated
// administrator and the account selected in the URL.
type Key struct {
	ID        string
	AccountID int64
	AdminID   int64
}

func (r Report) Key() Key {
	return Key{ID: r.ID, AccountID: r.AccountID, AdminID: r.AdminID}
}

var (
	ErrInvalid      = errors.New("invalid evaluation request")
	ErrUnavailable  = errors.New("evaluation unavailable")
	ErrRandomSource = errors.New("evaluation random source unavailable")
	ErrNotFound     = errors.New("evaluation not found")
	ErrConflict     = errors.New("evaluation conflict")
	ErrCancelled    = errors.New("evaluation cancelled")
)

// Store reserves a round before dispatch. An existing completed round is
// replayable but must never cause another upstream request.
type Store interface {
	Create(context.Context, Report) (*Report, error)
	Get(context.Context, Key) (*Report, error)
	List(ctx context.Context, accountID, adminID int64, page, pageSize int) ([]Report, int64, error)
	Claim(context.Context, Key, Round) error
	// ArmDispatch commits the one-shot permission. Only an observed call
	// becomes a confirmed call. After a crash, the armed state is unknown.
	ArmDispatch(context.Context, Key, int) error
	MarkCalled(context.Context, Key, int) error
	IsRunning(context.Context, Key) (bool, error)
	Finish(context.Context, Key, Round) (*Report, error)
	Cancel(context.Context, Key) (*Report, error)
}

func (r *Report) Summarize() {
	r.Stats, r.Fixed, r.Random = Stats{}, Stats{}, Stats{}
	for i := range r.Rounds {
		round := &r.Rounds[i]
		r.Stats.add(round)
		if round.Kind == "fixed" {
			r.Fixed.add(round)
		} else {
			r.Random.add(round)
		}
	}
}

func (s *Stats) add(round *Round) {
	if round.Called {
		s.Calls++
	} else if round.DispatchUncertain {
		s.DispatchUncertain++
	}
	switch round.Status {
	case "correct":
		s.Correct++
	case "incorrect":
		s.Incorrect++
	case "ungradable":
		s.Ungradable++
	case "failed":
		s.Failed++
	case "cancelled":
		s.Cancelled++
	}
	s.Scored = s.Correct + s.Incorrect
	s.Completed = s.Scored + s.Failed + s.Ungradable
	if s.Scored > 0 {
		value := float64(s.Correct) / float64(s.Scored)
		s.Accuracy = &value
	}
}
