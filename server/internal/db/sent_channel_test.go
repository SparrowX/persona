package db

import (
	"sync"
	"testing"
)

func TestChannelSendReleaseFencesNewAttempt(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, freshDatabase(t), HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const id = "same-message"
	first, err := d.ClaimChannelSend(ctx, id, "machine", "session")
	if err != nil || first == nil {
		t.Fatalf("initial claim: %v", err)
	}
	// Fail the first receipt write and the subsequent DELETE. The second
	// write must leave a recoverable intent, independently committed.
	if _, err := d.pool.Exec(ctx, `
		CREATE SEQUENCE attempts;
		CREATE FUNCTION fail_release() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF TG_OP = 'DELETE' OR (NEW.once_release IS NOT NULL AND nextval('attempts') = 1) THEN
		    RAISE EXCEPTION 'interrupted';
		  END IF;
		  RETURN NEW;
		END;
		$$;
		CREATE TRIGGER fail_release BEFORE UPDATE OR DELETE ON sent_messages
		  FOR EACH ROW EXECUTE FUNCTION fail_release()`); err != nil {
		t.Fatal(err)
	}
	if err := first.Settle(ctx, ""); err == nil {
		t.Fatal("expected deletion failure")
	}
	for _, target := range [][2]string{{"other", "session"}, {"machine", "other"}} {
		if got, err := d.ClaimChannelSend(ctx, id, target[0], target[1]); err != nil || got != nil {
			t.Fatalf("different target acquired the release: %v, %v", got, err)
		}
	}
	var wg sync.WaitGroup
	winners := make(chan *ChannelSend, 8)
	for range cap(winners) {
		wg.Go(func() {
			next, err := d.ClaimChannelSend(ctx, id, "machine", "session")
			if err != nil {
				t.Error(err)
			} else if next != nil {
				winners <- next
			}
		})
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("concurrent claim winners: %d", len(winners))
	}
	next := <-winners
	if next.token == first.token {
		t.Fatal("retry reused the original claim")
	}
	for _, stale := range []string{SendStateDelivered, SendStateUnknown, ""} {
		if err := first.Settle(ctx, stale); err != nil {
			t.Fatal(err)
		}
		var stillOwned bool
		err := d.QueryRow(ctx, `SELECT state = 'sending' AND once_claim = $2 AND once_release IS NULL
			FROM sent_messages WHERE client_msg_id = $1`, id, next.token).Scan(&stillOwned)
		if err != nil || !stillOwned {
			t.Fatalf("stale settlement %q touched replacement: %v", stale, err)
		}
	}
	if err := next.Settle(ctx, SendStateUnknown); err != nil {
		t.Fatal(err)
	}
	if err := next.Settle(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ClaimChannelSend(ctx, id, "machine", "session"); err != nil || got != nil {
		t.Fatalf("unknown outcome granted a retry: %v %v", got, err)
	}
}

func TestChannelSendNeverReclaimsUnprovenRows(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state, once_claim, once_release, echo)
		SELECT id, 'box', 's', state, claim, release, echo FROM (
		    VALUES ('legacy', 'sending', NULL::uuid, NULL::uuid, NULL::jsonb),
		           ('unbound', 'sending', NULL, gen_random_uuid(), NULL),
		           ('active', 'sending', gen_random_uuid(), NULL, NULL),
		           ('stale', 'sending', gen_random_uuid(), gen_random_uuid(), NULL),
		           ('uncertain', 'unknown', gen_random_uuid(), NULL, NULL),
		           ('delivered', 'delivered', gen_random_uuid(), NULL, NULL),
		           ('echo', 'sending', gen_random_uuid(), NULL, '{"line":"seen"}'::jsonb)
		) AS rows(id, state, claim, release, echo);
		UPDATE sent_messages SET once_release = once_claim WHERE client_msg_id IN ('uncertain', 'delivered', 'echo')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"legacy", "unbound", "active", "stale", "uncertain", "delivered", "echo"} {
		t.Run(id, func(t *testing.T) {
			if got, err := d.ClaimChannelSend(ctx, id, "box", "s"); err != nil || got != nil {
				t.Fatalf("unjustified retry: %v %v", got, err)
			}
		})
	}
}

func TestChannelSendReleasesKnownRefusal(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	claim, err := d.ClaimChannelSend(ctx, "id", "machine", "session")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v", err)
	}
	if err := claim.Settle(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if state, err := d.SendState(ctx, "id"); err != nil || state != "" {
		t.Fatalf("refusal left an active claim: %q %v", state, err)
	}
}

func TestChannelSendSettlementRetriesExactClaim(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, freshDatabase(t), HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.pool.Exec(ctx, `
		CREATE SEQUENCE attempts;
		CREATE FUNCTION interrupt_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF nextval('attempts') % 2 = 1 THEN
		    RAISE EXCEPTION 'interrupted confirmation';
		  END IF;
		  RETURN NEW;
		END;
		$$;
		CREATE TRIGGER interrupt_confirmation BEFORE UPDATE ON sent_messages
		  FOR EACH ROW EXECUTE FUNCTION interrupt_confirmation()`); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{SendStateDelivered, SendStateUnknown} {
		t.Run(state, func(t *testing.T) {
			first, err := d.ClaimChannelSend(ctx, state, "machine", "session")
			if err != nil || first == nil {
				t.Fatalf("initial claim: %v", err)
			}
			if err := first.Settle(ctx, state); err != nil {
				t.Fatal(err)
			}
			var settled bool
			err = d.QueryRow(ctx, `SELECT state = $1 AND once_claim = $2 AND once_release IS NULL
			    FROM sent_messages WHERE client_msg_id = $1`, state, first.token).Scan(&settled)
			if err != nil || !settled {
				t.Fatalf("first settlement failure lost original evidence: %v", err)
			}
			if next, err := d.ClaimChannelSend(ctx, state, "machine", "session"); next != nil || err != nil {
				t.Fatalf("settled attempt allowed another send: %v %v", next, err)
			}
		})
	}
}
