package notify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/fault"
)

const (
	slackMessageInterval = time.Second
	responseLimit        = 4096
	maxRetrySeconds      = int(catalog.MaxDeliveryDelay / time.Second)
	slackPartSize        = 12000
	slackAmpersand       = "&amp;"
	slackLessThan        = "&lt;"
	slackGreaterThan     = "&gt;"
)

var errLocalRateLimit = errors.New("slack delivery rate limited")

// partsLedger resumes one multipart Slack message after the prefix its outbox deliveries recorded and
// records every newly accepted prefix. Its zero value, outside the outbox, starts at the first part.
type partsLedger struct {
	record   func(catalog.Progress) error
	progress catalog.Progress
}

func (sender *Sender) slack(ctx context.Context, endpoint, body string) (time.Duration, error) {
	data, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: sender.slackEscaper.Replace(body)})
	if err != nil {
		return 0, fault.New("cannot encode Slack message")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return 0, fault.New("invalid Slack request")
	}

	request.Header.Set("Content-Type", "application/json")

	// Recording the previous part can take arbitrarily long. Pace the next message
	// from the actual start of this post, while sending reserves the whole sequence.
	sender.mutex.Lock()
	sender.next[endpoint] = time.Now().Add(slackMessageInterval)
	sender.mutex.Unlock()

	response, err := sender.HTTP.Do(request)
	if err != nil {
		return 0, fault.New("Slack transport failed")
	}
	defer func() {
		closeErr := response.Body.Close()
		if closeErr != nil {
			slog.Warn("close notification response", "error", closeErr)
		}
	}()

	// The status is the delivery. Reading the body afterwards must not replace it: a 2xx whose body
	// fails was still accepted, and a 429 has to keep Retry-After instead of becoming a read error.
	retry, statusErr := slackStatus(response)

	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, responseLimit))
	if readErr != nil {
		slog.Warn("read Slack response", "error", readErr)
	}

	return retry, statusErr
}

func slackStatus(response *http.Response) (time.Duration, error) {
	if response.StatusCode == http.StatusTooManyRequests {
		return slackRetryDelay(response.Header.Get("Retry-After")), fault.New("Slack rate limit")
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return time.Minute, fault.New(fmt.Sprintf("slack HTTP status %d", response.StatusCode))
	}

	return 0, nil
}

func slackRetryDelay(value string) time.Duration {
	seconds, err := strconv.Atoi(value)
	if err == nil && seconds > 0 {
		return time.Duration(min(seconds, maxRetrySeconds)) * time.Second
	}

	retryAt, err := http.ParseTime(value)
	if err != nil {
		return time.Minute
	}

	delay := time.Until(retryAt)
	if delay <= 0 {
		return time.Minute
	}

	// A date can be less than one second away, but the webhook still needs its usual interval.
	return min(max(delay, slackMessageInterval), catalog.MaxDeliveryDelay)
}

func (sender *Sender) reserve(ctx context.Context, key string) (time.Duration, error) {
	err := ctx.Err()
	if err != nil {
		return 0, fault.Wrap("notification cancelled", err)
	}

	sender.mutex.Lock()
	defer sender.mutex.Unlock()

	delay := time.Until(sender.next[key])
	if delay > 0 {
		return delay, errLocalRateLimit
	}

	if sender.sending[key] {
		return slackMessageInterval, errLocalRateLimit
	}

	sender.sending[key] = true

	return 0, nil
}

// Slack messages are split without truncating the sole notification evidence. A retry of the same
// rendering resumes after the parts the ledger recorded, so no accepted part is posted again.
func (sender *Sender) slackParts(
	ctx context.Context,
	endpoint, body string,
	ledger partsLedger,
) (time.Duration, error) {
	characters := []rune(body)
	sum := sha256.Sum256([]byte(body))
	fingerprint := hex.EncodeToString(sum[:])

	start := 0
	if ledger.progress.Fingerprint == fingerprint {
		start = min(max(ledger.progress.Sent, 0), len(characters))
	}

	for offset := start; offset < len(characters); {
		if offset > start {
			timer := time.NewTimer(slackMessageInterval)
			select {
			case <-ctx.Done():
				timer.Stop()

				return 0, fault.Wrap("notification cancelled", ctx.Err())
			case <-timer.C:
			}
		}

		end := slackPartEnd(characters, offset)

		delay, err := sender.slack(ctx, endpoint, string(characters[offset:end]))
		if err != nil {
			return delay, err
		}

		if end < len(characters) && ledger.record != nil {
			err = ledger.record(catalog.Progress{Fingerprint: fingerprint, Sent: end})
			if err != nil {
				return 0, err
			}
		}

		offset = end
	}

	return 0, nil
}

// Measure the escaped webhook text while keeping the saved offset in original runes.
// Prefer complete lines so a path stays readable unless a single line exceeds the limit.
func slackPartEnd(characters []rune, offset int) int {
	size, lineEnd := 0, offset

	for index := offset; index < len(characters); index++ {
		switch characters[index] {
		case '&':
			size += len(slackAmpersand)
		case '<':
			size += len(slackLessThan)
		case '>':
			size += len(slackGreaterThan)
		default:
			size++
		}

		if size > slackPartSize {
			if lineEnd > offset {
				return lineEnd
			}

			return index
		}

		if characters[index] == '\n' {
			lineEnd = index + 1
		}
	}

	return len(characters)
}
