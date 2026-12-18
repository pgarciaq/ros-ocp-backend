-- Reverse of 000241: drop the staged Kruize experiment deletions.
--
-- After this, a cleanup that dies between the analytics deletes and the Kruize
-- delete loop again loses the experiment names, and the destroyed source's
-- experiments stay in Kruize until someone removes them by hand. Drain the
-- Sources destroy backlog before downgrading if any row here is present.
DROP TABLE IF EXISTS kruize_experiment_deletions;
