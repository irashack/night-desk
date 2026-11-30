-- A lease claimed for a late edition (a run missed at its deadline) may report
-- "empty": nothing to draft yet, so the attempt and the missed state return.
ALTER TABLE draft_run_leases ADD COLUMN late INTEGER NOT NULL DEFAULT 0;
