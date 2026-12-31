// Package notify delivers durable repository events through email and Slack adapters.
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

const (
	transportTimeout    = 15 * time.Second
	maxBackoffExponent  = 12
	digestMaxPaths      = 2000
	digestEmailBytes    = 512 << 10
	digestSlackRunes    = 4 * slackPartSize
	digestMinDeliveries = 2
	defaultSubject      = `fsledger {{.Host}} / {{.Repository}}: {{.Event}}` +
		`{{if not (or (eq .Event "error") (eq .Event "recovery"))}} ` +
		`({{.Count}}: +{{.Added}} ~{{.Modified}} -{{.Deleted}}){{end}}`
	// codeLegend explains Detail.Code in alerts and reports; examples/templates/change.yaml repeats it.
	codeLegend = `C = Creado; D = Borrado; M = Contenido; P = Solo permisos o atributos; MP = Contenido y permisos.
T = Fecha retrocedida (mtime anterior a btime) sin otro cambio comprobado.
— = Sin evidencia suficiente para clasificar.
`
	// backdatedWarning renders a Detail.BackdatedBy duration in alerts and reports.
	backdatedWarning = `AVISO: mtime es {{duration .}} anterior a btime, la creación de esta versión del fichero:
fecha conservada al copiar (tar, rsync -a, cp -p) o falseada.
`
	// suspiciousNotice heads the alerts of suspicious events, and pathMarks repeats the warnings of a path that is
	// listed without its fields.
	suspiciousNotice = `{{if eq .Event "suspicious"}}Posible código malicioso según su contenido, nombre o ubicación.
Puede ser código legítimo: hay que revisarlo.
{{end}}`
	pathMarks = `{{if .BackdatedBy}}  [mtime anterior a btime]{{end}}{{range
.Suspicions}}  [{{.}}]{{end}}`
	// Up to Message.DetailLimit paths every detail is listed with its fields. Larger summaries (plugin
	// or core updates) list every path grouped by actor and change ID without per-path fields, so one
	// email carries up to digestMaxPaths paths instead of being split every few hundred. The shared
	// detection method is computed once per message. Stored evidence is unchanged either way.
	defaultBody = `{{$common := .CommonDetection}}Servidor: {{.Host}} ({{.Hostname}})
Repositorio: {{.Repository}}
{{if or (eq .Event "error") (eq .Event "recovery")}}{{if eq .Event "error"}}Estado: incidencia detectada.
{{else}}Estado: recuperado.
{{end}}{{if .ChangeID}}ID de aviso: {{.ChangeID}}
{{end}}{{if .Reason}}{{if eq .Event "recovery"}}Incidencia resuelta{{else}}Motivo{{end}}: {{.DisplayReason}}
{{end}}{{else}}` + suspiciousNotice + `Observaciones: {{.Count}} (+{{.Added}} ~{{.Modified}} -{{.Deleted}})
{{if .ChangeID}}Cambio: {{.ChangeID}}
{{end}}{{with $common}}Detección: {{.}}
{{end}}{{if .Details}}{{if .Detailed}}
Elementos cambiados
Clave  Ruta
{{range .Details}}{{printf "%-5s" .Code}}  {{printf "%q" .Path}}
{{end}}
` + codeLegend + `
Detalle de cambios
{{range .Details}}
Ruta: {{printf "%q" .Path}} / {{.Code}}
{{range .Suspicions}}AVISO: {{.}}
{{end}}{{if .ChangeID}}ID de cambio: {{.ChangeID}}
{{end}}Observado: {{localtime .Observed}}
{{if not $common}}{{with .Detection}}Detección: {{.}}
{{end}}{{end}}Actor:{{with .ActorLines}}{{range .}}
    {{.}}{{end}}{{else}} sin evidencia{{end}}
{{with .BackdatedBy}}` + backdatedWarning + `{{end}}{{range .DisplayFields}}{{.Field}}: {{.Before}} -> {{.After}}
{{else}}Sin diferencias de campos visibles.
{{end}}{{end}}{{else}}
Elementos cambiados, agrupados por actor
Más de {{.DetailLimit}} rutas: se omite el detalle de campos por ruta; el catálogo conserva la evidencia completa.
` + codeLegend + `{{$actor := "\x00"}}{{$change := "\x00"}}{{range .Details}}
{{- if or (ne .Actor $actor) (ne .ChangeID $change)}}{{$actor = .Actor}}{{$change = .ChangeID}}
{{if .ChangeID}}ID de cambio: {{.ChangeID}}
{{end}}{{if not $common}}{{with .Detection}}Detección: {{.}}
{{end}}{{end}}Actor:{{with .ActorLines}}{{range .}}
    {{.}}{{end}}{{else}} sin evidencia{{end}}
Clave  Ruta
{{end}}{{printf "%-5s" .Code}}  {{printf "%q" .Path}}` + pathMarks + `
{{end}}{{end}}{{end}}{{end}}`
)

//nolint:gochecknoglobals // Parsed once and only executed after initialization.
var builtinTemplate = config.Template{
	Subject: template.Must(config.NotificationTemplate("notification:subject").Parse(defaultSubject)),
	Body:    template.Must(config.NotificationTemplate("notification:body").Parse(defaultBody)),
}

type renderedNotification struct {
	subject   string
	body      string
	messageID string
}

func (rendered renderedNotification) slackText() string {
	return rendered.subject + "\n" + rendered.body
}

// Sender contains injectable clients for isolated HTTP/SMTP transport tests.
type Sender struct {
	slackEscaper *strings.Replacer
	next         map[string]time.Time
	HTTP         *http.Client
	TLS          *tls.Config
	templates    map[string]config.Template
	// sending holds each webhook until every part of the message posted to it is accepted or one fails: a part
	// slower than the interval must not let another message in between.
	sending map[string]bool
	mutex   sync.Mutex
}

// New constructs bounded transport clients; redirects cannot leak a webhook secret.
func New(templates map[string]config.Template) *Sender {
	compiled := make(map[string]config.Template, len(templates)+1)

	maps.Copy(compiled, templates)

	compiled[""] = builtinTemplate

	return &Sender{
		slackEscaper: strings.NewReplacer("&", slackAmpersand, "<", slackLessThan, ">", slackGreaterThan),
		mutex:        sync.Mutex{}, next: make(map[string]time.Time), sending: make(map[string]bool),
		HTTP: &http.Client{
			Transport: nil, Jar: nil,
			Timeout:       transportTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
		TLS:       nil,
		templates: compiled,
	}
}

type limitedBuffer struct {
	bytes.Buffer

	remaining int
}

func (buffer *limitedBuffer) Write(data []byte) (int, error) {
	if len(data) > buffer.remaining {
		return 0, fault.New("notification template exceeds output limit")
	}

	count, err := buffer.Buffer.Write(data)
	buffer.remaining -= count

	return count, fault.Wrap("render notification", err)
}

// Send returns a retry delay and sanitized failure; it never logs the destination secret. The outbox
// passes its deliveries' ledger so a multipart Slack message resumes after the parts already accepted.
func (sender *Sender) Send(
	ctx context.Context,
	notifier config.Notifier,
	message catalog.Message,
	resume *partsLedger,
) (time.Duration, error) {
	ledger := partsLedger{}
	if resume != nil {
		ledger = *resume
	}

	if notifier.Type == config.NotifierSlack {
		sender.mutex.Lock()
		delay := time.Until(sender.next[notifier.URL])
		sender.mutex.Unlock()

		if delay > 0 {
			return delay, errLocalRateLimit
		}
	}

	rendered, err := sender.render(notifier, message)
	if err != nil {
		return time.Hour, err
	}

	return sender.deliver(ctx, notifier, rendered, ledger)
}

// Run retries the persistent outbox independently of repository work. Each start gives the deliveries
// that stopped retrying a new retry cycle.
func (sender *Sender) Run(
	ctx context.Context,
	store *catalog.Store,
	notifiers map[string]config.Notifier,
	logger *slog.Logger,
) {
	routing := destinations(notifiers)

	retried, err := store.RetryExhausted(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		logger.Warn("outbox update failed", "error", err)
	case retried > 0:
		logger.Info("exhausted notifications retried", "repository", store.Repository, "deliveries", retried)
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := sender.deliverPending(ctx, store, routing, logger)
			if err != nil && ctx.Err() == nil {
				logger.Warn("outbox update failed", "error", err)
			}
		}
	}
}

// deliver sends text rendered once, whether for a single message or while sizing a digest.
func (sender *Sender) deliver(
	ctx context.Context,
	notifier config.Notifier,
	rendered renderedNotification,
	ledger partsLedger,
) (time.Duration, error) {
	switch notifier.Type {
	case config.NotifierSlack:
		delay, err := sender.reserve(ctx, notifier.URL)
		if err != nil {
			return delay, err
		}

		delay, sendErr := sender.slackParts(ctx, notifier.URL, rendered.slackText(), ledger)

		sender.mutex.Lock()
		delete(sender.sending, notifier.URL)

		if delay > 0 {
			sender.next[notifier.URL] = time.Now().Add(delay)
		}
		sender.mutex.Unlock()

		return delay, sendErr
	case config.NotifierEmail:
		return 0, sender.email(ctx, notifier, rendered)
	default:
		return time.Hour, fault.New("notifier unavailable")
	}
}

// finishDeliveries records one transport outcome for every delivery and returns how many stopped retrying.
func finishDeliveries(
	ctx context.Context,
	store *catalog.Store,
	deliveries []catalog.Delivery,
	delay time.Duration,
	sendErr error,
) (int, error) {
	identifiers := make([]int64, len(deliveries))
	attempts := 0

	for index, delivery := range deliveries {
		identifiers[index] = delivery.ID
		attempts = max(attempts, delivery.Attempts)
	}

	switch {
	case sendErr == nil:
		return 0, store.DeliveredMany(ctx, identifiers)
	case errors.Is(sendErr, errLocalRateLimit):
		return 0, store.DeferMany(ctx, identifiers, delay)
	}

	backoff := time.Second * time.Duration(1<<min(attempts+1, maxBackoffExponent))

	jitter, err := rand.Int(rand.Reader, big.NewInt(int64(time.Second)))
	if err == nil {
		backoff += time.Duration(jitter.Int64())
	}

	record := store.RetryMany
	if errors.Is(sendErr, errRecipientRejected) {
		record = store.RejectMany
	}

	return record(ctx, identifiers, max(delay, backoff), sendErr.Error())
}

type destination struct {
	version  string
	notifier config.Notifier
}

func destinations(notifiers map[string]config.Notifier) map[string]destination {
	result := make(map[string]destination, len(notifiers))
	for name, notifier := range notifiers {
		result[name] = destination{notifier: notifier, version: config.NotifierVersion(notifier)}
	}

	return result
}

func (sender *Sender) render(notifier config.Notifier, message catalog.Message) (renderedNotification, error) {
	if message.Event == catalog.ReportEvent {
		return renderReport(message)
	}

	parsed, exists := sender.templates[notifier.Template]
	if !exists || parsed.Subject == nil || parsed.Body == nil {
		return renderedNotification{}, fault.New("notification template unavailable")
	}

	rendered, err := renderTemplate(parsed, message)
	// A file name or a reason may hold a line break: it must neither end the header nor keep the alert from being
	// sent. CheckTemplates rejects a template that writes one itself.
	rendered.subject = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(rendered.subject)

	return rendered, err
}

// renderTemplate keeps the text/template error, which names the failing part, line and action.
func renderTemplate(parsed config.Template, message catalog.Message) (renderedNotification, error) {
	const maxMessage = 16 << 20

	subject := limitedBuffer{Buffer: bytes.Buffer{}, remaining: maxMessage}

	err := parsed.Subject.Execute(&subject, message)
	if err != nil {
		return renderedNotification{}, fault.Wrap("render notification subject", err)
	}

	body := limitedBuffer{Buffer: bytes.Buffer{}, remaining: subject.remaining}

	err = parsed.Body.Execute(&body, message)
	if err != nil {
		return renderedNotification{}, fault.Wrap("render notification body", err)
	}

	return renderedNotification{subject: subject.String(), body: body.String(), messageID: ""}, nil
}

func (sender *Sender) deliverPending(
	ctx context.Context,
	store *catalog.Store,
	notifiers map[string]destination,
	logger *slog.Logger,
) error {
	deliveries, err := store.Due(ctx)
	if err != nil {
		return err
	}

	for _, digest := range catalog.MergeMessages(deliveries) {
		err = ctx.Err()
		if err != nil {
			return fault.Wrap("delivery cancelled", err)
		}

		err = sender.deliverDigest(ctx, store, notifiers, logger, digest)
		if err != nil {
			return err
		}
	}

	return nil
}

func (sender *Sender) deliverDigest(
	ctx context.Context,
	store *catalog.Store,
	notifiers map[string]destination,
	logger *slog.Logger,
	digest catalog.Digest,
) error {
	target, ok := notifiers[digest.Destination]
	delay := time.Hour

	var sendErr error

	if ok && digest.Version == target.version {
		var rendered *renderedNotification

		digest, rendered = sender.digestChunk(target.notifier, digest)

		// Progress and confirmation must outlive a stop arriving after the send, or a restart sends it again.
		ledger := outboxLedger(context.WithoutCancel(ctx), store, digest.Deliveries)
		if rendered != nil {
			delay, sendErr = sender.deliver(ctx, target.notifier, *rendered, ledger)
		} else {
			delay, sendErr = sender.Send(ctx, target.notifier, digest.Message, &ledger)
		}
	} else {
		sendErr = fault.New("destination removed or changed")
	}

	// A send the stop interrupted is not a failed attempt: the restart retries it.
	if sendErr != nil && ctx.Err() != nil {
		return fault.Wrap("delivery cancelled", ctx.Err())
	}

	if sendErr != nil && !errors.Is(sendErr, errLocalRateLimit) {
		logger.Warn("notification delivery deferred", "destination", digest.Destination, "error", sendErr)
	}

	exhausted, err := finishDeliveries(context.WithoutCancel(ctx), store, digest.Deliveries, delay, sendErr)
	if err != nil {
		return err
	}

	// Logged once: the outbox keeps these deliveries, and status warns about them, but no longer retries them.
	if exhausted > 0 {
		logger.Warn(
			"notification retries exhausted; deliveries kept queued",
			"repository", digest.Message.Repository,
			"destination", digest.Destination,
			"deliveries", exhausted,
			"attempts", catalog.MaxDeliveryAttempts,
			"error", sendErr,
		)
	}

	if sendErr == nil {
		logDigest(logger, digest)
	}

	return nil
}

// outboxLedger records progress on every delivery of the digest in one transaction. The fingerprint covers
// the whole rendering, so the first delivery's progress resumes only a digest rendered exactly as before.
func outboxLedger(ctx context.Context, store *catalog.Store, deliveries []catalog.Delivery) partsLedger {
	identifiers := make([]int64, len(deliveries))
	for index, delivery := range deliveries {
		identifiers[index] = delivery.ID
	}

	return partsLedger{
		record:   func(progress catalog.Progress) error { return store.ProgressMany(ctx, identifiers, progress) },
		progress: deliveries[0].Progress,
	}
}

func logDigest(logger *slog.Logger, digest catalog.Digest) {
	logger.Info(
		"notification digest delivered",
		"repository", digest.Message.Repository,
		"event", digest.Message.Event,
		"destination", digest.Destination,
		"deliveries", len(digest.Deliveries),
		"paths", digest.Message.Count,
		"added", digest.Message.Added(),
		"modified", digest.Message.Modified(),
		"deleted", digest.Message.Deleted(),
		"first_path", firstPath(digest.Message),
	)
}

// digestChunk returns the longest prefix that fits the destination, with the text rendered while
// measuring it so the accepted candidate is neither merged nor rendered again.
func (sender *Sender) digestChunk(
	notifier config.Notifier,
	digest catalog.Digest,
) (catalog.Digest, *renderedNotification) {
	if len(digest.Deliveries) < digestMinDeliveries {
		return digest, nil
	}

	upper := len(digest.Deliveries)
	paths, detailed := 0, 0

	for index, delivery := range digest.Deliveries {
		if index > 0 && paths+delivery.Message.Count > digestMaxPaths {
			upper = index

			break
		}

		paths += delivery.Message.Count
		if paths <= digest.Message.DetailLimit() {
			detailed = index + 1
		}
	}

	candidate := mergedPrefix(digest, upper)
	if upper == 1 {
		// A single delivery is indivisible even when oversized; Send renders it once.
		return candidate, nil
	}

	if rendered, fits := sender.digestFits(notifier, candidate.Message); fits {
		return candidate, &rendered
	}

	best := mergedPrefix(digest, 1)

	var bestRendered *renderedNotification

	// The first compact prefix can be smaller than the last detailed one.
	// Search each rendering separately, preferring the longer compact prefixes.
	search := func(start, end int) {
		sort.Search(end-start, func(extra int) bool {
			prefix := mergedPrefix(digest, start+extra)

			rendered, fits := sender.digestFits(notifier, prefix.Message)
			if fits {
				best, bestRendered = prefix, &rendered
			}

			return !fits
		})
	}

	split := min(upper, max(digestMinDeliveries, detailed+1))
	search(split, upper)

	if bestRendered == nil {
		search(digestMinDeliveries, split)
	}

	return best, bestRendered
}

func mergedPrefix(digest catalog.Digest, count int) catalog.Digest {
	if count == len(digest.Deliveries) {
		return digest
	}

	return catalog.MergeMessages(digest.Deliveries[:count])[0]
}

func (sender *Sender) digestFits(
	notifier config.Notifier,
	message catalog.Message,
) (renderedNotification, bool) {
	rendered, err := sender.render(notifier, message)
	if err != nil {
		return rendered, false
	}

	if notifier.Type == config.NotifierSlack {
		return rendered, utf8.RuneCountInString(rendered.slackText()) <= digestSlackRunes
	}

	return rendered, len(rendered.subject)+len(withFooter(rendered.body)) <= digestEmailBytes
}

func firstPath(message catalog.Message) string {
	if len(message.Details) > 0 {
		return string(message.Details[0].Path)
	}

	return ""
}
