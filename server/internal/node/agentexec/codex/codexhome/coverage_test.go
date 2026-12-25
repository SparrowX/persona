package codexhome

import "testing"

func TestListCoverageCarriesOnlyHomesNothingCanHaveChanged(t *testing.T) {
	const home = "/h"
	listed := map[string]int{home: 1}
	build := func(listed, procs map[string]int, scanned bool, threads int) *ListCoverage {
		c := NewListCoverage([]string{home}, listed, procs, scanned)
		for range threads {
			c.Thread(home)
		}
		return c
	}
	connected := build(listed, nil, true, 1)
	connected.Activate(home)
	for name, tc := range map[string]struct {
		c      *ListCoverage
		reason string
		want   bool
	}{
		"no slot":           {build(listed, nil, true, 1), ReasonWorkerSlotsBusy, true},
		"no budget left":    {build(listed, nil, true, 1), ReasonListBudgetSpent, true},
		"no threads":        {build(map[string]int{home: 0}, nil, true, 0), ReasonWorkerSlotsBusy, true},
		"stalled":           {build(listed, nil, true, 1), ReasonStall, false},
		"failed":            {build(listed, nil, true, 1), ReasonError, false},
		"unknown reason":    {build(listed, nil, true, 1), "", false},
		"never listed":      {build(nil, nil, true, 0), ReasonWorkerSlotsBusy, false},
		"new thread":        {build(listed, nil, true, 2), ReasonWorkerSlotsBusy, false},
		"running":           {build(listed, map[string]int{home: 1}, true, 1), ReasonWorkerSlotsBusy, false},
		"incomplete scan":   {build(listed, nil, false, 1), ReasonWorkerSlotsBusy, false},
		"connected":         {connected, ReasonWorkerSlotsBusy, false},
		"no list was built": {nil, ReasonWorkerSlotsBusy, false},
	} {
		if got := tc.c.Carries(home, tc.reason); got != tc.want {
			t.Errorf("%s: carried %t, want %t", name, got, tc.want)
		}
		if got := tc.c.Missing(map[string]string{home: tc.reason}) == 0; got != tc.want {
			t.Errorf("%s: complete %t, want %t", name, got, tc.want)
		}
	}
}

func TestListCoverageKeepsWhatAnUnreadHomeHad(t *testing.T) {
	c := NewListCoverage([]string{"read", "unread", "new"}, map[string]int{"unread": 1, "pruned": 3}, nil, true)
	for _, home := range []string{"read", "unread", "unread"} {
		c.Thread(home)
	}
	next := c.Published(func(home string) bool { return home != "read" })
	if len(next) != 2 || next["read"] != 1 || next["unread"] != 1 {
		t.Fatalf("published = %v", next)
	}
}
