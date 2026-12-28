package catalog

import (
	"context"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"
)

// NextReport closes a due observation period in bounded, durable chunks. New observations
// belong to the next period even while AI generation or SMTP delivery is in progress.
//
//nolint:nilnil // A nil draft explicitly means no report is due; it is not an error.
func (store *Store) NextReport(ctx context.Context) (*ReportDraft, error) {
	for {
		draft, err := store.nextReportStep(ctx)
		if err != nil || draft != nil {
			return draft, err
		}

		pending, err := store.reportMaintenancePending(ctx)
		if err != nil {
			return nil, err
		}

		if !pending {
			return nil, nil
		}
	}
}

//nolint:nilnil // A nil draft means no report is due or aggregation needs another bounded step.
func (store *Store) nextReportStep(ctx context.Context) (*ReportDraft, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	if !store.reports.Enabled {
		return nil, nil
	}

	cleanErr := store.cleanReportEvidence(ctx)
	if cleanErr != nil {
		return nil, cleanErr
	}

	err := ctx.Err()
	if err != nil {
		return nil, fault.Wrap("prepare report", err)
	}

	draft, err := store.readReportDraft()
	if err != nil || draft != nil {
		return draft, err
	}

	now := store.now()
	if store.state.Reports.Period.ID == "" && now.Before(time.Unix(0, store.state.Reports.Next)) {
		return nil, store.advanceReport(now)
	}

	transaction := store.begin()
	defer resource.Close(transaction.batch)

	if transaction.state.Reports.Period.ID == "" {
		store.startReportPeriod(transaction, now)
	}

	period := transaction.state.Reports.Period
	if period.Aggregate != nil {
		return store.nextSummary(ctx, transaction, now)
	}

	return store.nextDetailedReport(ctx, transaction, now)
}

// advanceReport schedules again a report that is later than the next occurrence, which only happens when the clock
// was set back after scheduling it: until that date there would be no reports. The caller holds store.mutex.
func (store *Store) advanceReport(now time.Time) error {
	next := store.reportCalendar.Next(now).UnixNano()
	if next >= store.state.Reports.Next {
		return nil
	}

	return store.commitBatch(func(transaction *transaction) error {
		state := &transaction.state.Reports
		state.Next, state.Since = next, min(state.Since, now.UnixNano())

		return nil
	})
}

func (store *Store) nextDetailedReport(
	ctx context.Context,
	transaction *transaction,
	now time.Time,
) (*ReportDraft, error) {
	period := transaction.state.Reports.Period

	items, sequences, more, err := store.reportItems(ctx, period.After, period.Through)
	if err != nil {
		return nil, err
	}

	var draft *ReportDraft
	if len(items) > 0 || store.reports.SendEmpty || period.Part > 1 {
		draft = &ReportDraft{Destinations: period.Destinations, Message: reportMessage(store, period, items, more)}
		transaction.put([]byte(reportDraftKey), draft)
	}

	for _, sequence := range sequences {
		transaction.remove(numberKey(reportJournalPrefix, sequence))
	}

	// The next part resumes after the removed entries instead of skipping their tombstones again.
	if len(sequences) > 0 {
		transaction.state.Reports.Period.After = sequences[len(sequences)-1]
	}

	transaction.state.Reports.Pending -= int64(len(items))

	transaction.state.Reports.Period.Part++
	if !more {
		store.finishReportPeriod(transaction, now, draft == nil)
	}

	return draft, transaction.commit()
}

func (store *Store) startReportPeriod(transaction *transaction, now time.Time) {
	state := &transaction.state.Reports

	destinations := make(map[string]string, len(store.reports.Use))
	for _, destination := range store.reports.Use {
		destinations[destination] = store.versions[destination]
	}

	state.Period = reportPeriod{
		Aggregate: nil, After: state.Through,
		ID: changeID(), Destinations: destinations, From: state.Since, Until: now.UnixNano(),
		Through: state.Sequence, Part: 1, CoverageGap: state.CoverageGap || store.scanActive,
	}
	if state.Format == config.ReportSummary {
		state.Period.Aggregate = &ReportAggregate{
			After: state.Through, Through: state.Sequence,
			Cursor: state.Through, Observations: 0, Counts: ReportCounts{}, Sample: nil,
		}
	}

	state.CoverageGap = false
}

func (store *Store) reportItems(ctx context.Context, after, through int64) ([]ReportItem, []int64, bool, error) {
	var (
		items     []ReportItem
		sequences []int64
	)

	bytes, more := 0, false
	err := store.iterateReportRange(ctx, after, through, func(sequence int64, data []byte) error {
		if len(items) >= notificationBatchPaths || (len(items) > 0 && bytes+len(data) > notificationBatchBytes) {
			more = true

			return errStop
		}

		var item ReportItem

		decodeErr := decode(data, &item, "decode report event")
		if decodeErr != nil {
			return decodeErr
		}

		items = append(items, item)
		sequences = append(sequences, sequence)
		bytes += len(data)

		return nil
	})

	return items, sequences, more, withoutStop(err)
}

// PreviewReport reads a bounded first part without consuming evidence, calling AI or sending mail.
func (store *Store) PreviewReport(ctx context.Context) (Message, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	err := ctx.Err()
	if err != nil {
		return Message{}, fault.Wrap("preview report", err)
	}

	draft, err := store.readReportDraft()
	if err != nil {
		return Message{}, err
	}

	if draft != nil {
		return draft.Message, nil
	}

	state := store.state.Reports
	if state.Since == 0 {
		return Message{}, fault.New("reports have not recorded an observation period yet")
	}

	period := state.Period
	if period.ID == "" {
		period = reportPeriod{
			Aggregate: nil, After: state.Through,
			ID: "preview", Destinations: nil, From: state.Since, Until: store.now().UnixNano(),
			Through: state.Sequence, Part: 1, CoverageGap: state.CoverageGap,
		}
	}

	if period.Aggregate != nil || (state.Period.ID == "" && state.Format == config.ReportSummary) {
		return store.previewSummary(ctx, period)
	}

	items, _, more, err := store.reportItems(ctx, period.After, period.Through)

	return reportMessage(store, period, items, more), err
}
