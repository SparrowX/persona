package logread

// LogicalRootActivityJoins is the single-conversation root activity read.
const LogicalRootActivityJoins = LogicalRootFallbackJoins + LogicalRootItemJoin

// LogicalRootFallbackJoins reads the root's non-item activity timestamps.
const LogicalRootFallbackJoins = `
 LEFT JOIN LATERAL (SELECT h.updated_at FROM conversation_histories h
	WHERE h.machine_id=c.machine_id AND h.session_id=c.session_id AND h.tail_seq>0 LIMIT 1) root_hist ON true
 LEFT JOIN LATERAL (SELECT n.updated_at FROM node_sessions n
	WHERE n.machine_id=c.machine_id AND n.session_id=c.session_id LIMIT 1) root_ns ON true
 LEFT JOIN LATERAL (SELECT v.seen_at,v.last_user_msg_at FROM session_views v
	WHERE v.machine_id=c.machine_id AND v.session_id=c.session_id LIMIT 1) root_sv ON true`

// LogicalRootItemJoin reads only the latest root item's top-level timestamp string.
const LogicalRootItemJoin = `
 LEFT JOIN LATERAL (
	SELECT CASE
		WHEN jsonb_typeof(p.doc)='object' THEN
			CASE WHEN jsonb_typeof(p.doc->'ts')='string' THEN p.doc->>'ts' END
	END AS ts
	FROM (
		SELECT CASE WHEN pg_input_is_valid(v.txt,'jsonb') THEN v.txt::jsonb END AS doc
		FROM (
			SELECT convert_from(ci.payload,'UTF8') AS txt
			FROM conversation_items ci
			WHERE ci.machine_id=c.machine_id AND ci.session_id=c.session_id
			ORDER BY ci.seq DESC, ci.position DESC, ci.item_id DESC LIMIT 1
		) v
	) p
 ) root_item ON true`

// LogicalSegmentActivityJoins is the single-conversation segment activity read.
const LogicalSegmentActivityJoins = LogicalSegmentFallbackJoin + LogicalSegmentItemJoin

// LogicalSegmentFallbackJoin reads the segment history's activity timestamp.
const LogicalSegmentFallbackJoin = `
 LEFT JOIN LATERAL (SELECT h.updated_at FROM conversation_histories h
	WHERE h.machine_id=s.machine_id AND h.session_id=s.session_id AND h.tail_seq>0 LIMIT 1) seg_hist ON true`

// LogicalSegmentItemJoin reads only the latest segment item's top-level timestamp string.
const LogicalSegmentItemJoin = `
 LEFT JOIN LATERAL (
	SELECT CASE
		WHEN jsonb_typeof(p.doc)='object' THEN
			CASE WHEN jsonb_typeof(p.doc->'ts')='string' THEN p.doc->>'ts' END
	END AS ts
	FROM (
		SELECT CASE WHEN pg_input_is_valid(v.txt,'jsonb') THEN v.txt::jsonb END AS doc
		FROM (
			SELECT convert_from(ci.payload,'UTF8') AS txt
			FROM conversation_items ci
			WHERE ci.machine_id=s.machine_id AND ci.session_id=s.session_id
			ORDER BY ci.seq DESC, ci.position DESC, ci.item_id DESC LIMIT 1
		) v
	) p
 ) seg_item ON true`
