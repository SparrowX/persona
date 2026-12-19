package devices

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modelname"
)

// Token usage by model (#23284, docs/server/machines.md "Token usage by project"): By project's ranges again, split by
// model, and the columns the web stacks by model (the last 7 days, today's hours). Every machine's rows summed by
// model (db.UsageSpans), so a range's models add up to the calendar's total for the same days. The hub folds the ids
// of one model into one key and gives the five largest of the week their color slots; the apps only draw them.

// modelWeek is the last 7 days by model (each day's tokens by folded key) and today's hours by model.
type modelWeek struct {
	days  []map[string]devicewire.UsageTokens // usageProjectDays of them, oldest first
	hours []map[string]int64                  // today's hours, as hourBounds has them
}

// usageModelWeek reads the week's days and today's hours by model.
func (d *Devices) usageModelWeek(ctx context.Context, dayBounds, hourBounds []time.Time) (modelWeek, error) {
	days, _, err := d.usageSpans(ctx, dayBounds, db.UsageByModel)
	if err != nil {
		return modelWeek{}, err
	}
	hours, _, err := d.usageSpans(ctx, hourBounds, db.UsageByModel)
	if err != nil {
		return modelWeek{}, err
	}
	w := modelWeek{days: make([]map[string]devicewire.UsageTokens, len(dayBounds)-1), hours: make([]map[string]int64, len(hourBounds)-1)}
	for i := range w.days {
		w.days[i] = map[string]devicewire.UsageTokens{}
	}
	for i := range w.hours {
		w.hours[i] = map[string]int64{}
	}
	for _, s := range days {
		if s.Span < 0 || s.Span >= len(w.days) {
			continue
		}
		k := modelname.Bare(s.Model)
		t := w.days[s.Span][k]
		addTokens(&t, spanUsageTokens(s))
		w.days[s.Span][k] = t
	}
	for _, s := range hours {
		if s.Span >= 0 && s.Span < len(w.hours) {
			w.hours[s.Span][modelname.Bare(s.Model)] += tokensTotal(spanUsageTokens(s))
		}
	}
	return w, nil
}

// rangeModels is the last `days` days' tokens by model.
func (w modelWeek) rangeModels(days int) map[string]devicewire.UsageTokens {
	out := map[string]devicewire.UsageTokens{}
	for i, day := range w.days {
		if !inRange(i, days) {
			continue
		}
		for k, t := range day {
			sum := out[k]
			addTokens(&sum, t)
			out[k] = sum
		}
	}
	return out
}

// slots are the week's largest models' color slots: 1 for the largest, up to UsageModelSlots; "" (no model named)
// and models with nothing used get none.
func (w modelWeek) slots() map[string]int {
	week := w.rangeModels(usageProjectDays)
	keys := make([]string, 0, len(week))
	for k, t := range week {
		if k != "" && tokensTotal(t) > 0 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(tokensTotal(week[b]), tokensTotal(week[a])), cmp.Compare(a, b))
	})
	out := map[string]int{}
	for i, k := range keys[:min(len(keys), devicewire.UsageModelSlots)] {
		out[k] = i + 1
	}
	return out
}

// models is one range's models, largest first, each with its slot and its share of the range's total (theirs added
// up: the calendar's total for the same days).
func (w modelWeek) models(days int, slots map[string]int) []devicewire.UsageModel {
	sums := w.rangeModels(days)
	var whole int64
	for _, t := range sums {
		whole += tokensTotal(t)
	}
	out := []devicewire.UsageModel{}
	for k, t := range sums {
		if tokensTotal(t) > 0 {
			out = append(out, devicewire.UsageModel{Key: k, Slot: slots[k], Share: share(tokensTotal(t), whole), Tokens: t})
		}
	}
	slices.SortFunc(out, func(a, b devicewire.UsageModel) int {
		return cmp.Or(cmp.Compare(tokensTotal(b.Tokens), tokensTotal(a.Tokens)), cmp.Compare(a.Key, b.Key))
	})
	return out
}

// bySlot is a column's tokens by slot: [0] Other, [1] to [UsageModelSlots] the slots' models.
func bySlot(tokens map[string]int64, slots map[string]int) []int64 {
	out := make([]int64, devicewire.UsageModelSlots+1)
	for k, n := range tokens {
		out[slots[k]] += n
	}
	return out
}

// addModels puts the models into the projects' answer: each range's models and the columns.
func (d *Devices) addModels(ctx context.Context, out *devicewire.UsageProjects, dayBounds []time.Time, now time.Time) error {
	loc := d.location()
	hourBounds := usageHourBounds(now, loc, 1)
	w, err := d.usageModelWeek(ctx, dayBounds, hourBounds)
	if err != nil {
		return err
	}
	slots := w.slots()
	for i := range out.Ranges {
		r := &out.Ranges[i]
		r.Models = w.models(r.Days, slots)
	}
	out.ModelDays = make([]devicewire.UsageModelDay, len(w.days))
	for i, day := range w.days {
		totals := make(map[string]int64, len(day))
		for k, t := range day {
			totals[k] = tokensTotal(t)
		}
		out.ModelDays[i] = devicewire.UsageModelDay{Date: dayBounds[i].Format(time.DateOnly), Slots: bySlot(totals, slots)}
	}
	out.ModelHours = make([]devicewire.UsageModelHour, len(w.hours))
	for i, hour := range w.hours {
		t := hourBounds[i].In(loc)
		out.ModelHours[i] = devicewire.UsageModelHour{T: t.Unix(), Hour: t.Hour(), Slots: bySlot(hour, slots)}
	}
	return nil
}
