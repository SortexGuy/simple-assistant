-- Whether a source answers the owner's own "#" commands, the one thing Fidus may send from a source (see AGENTS.md).
-- Only WhatsApp can; its sources answer unless the owner opts out, and nothing else ever does.
ALTER TABLE sources ADD COLUMN commands INTEGER NOT NULL DEFAULT 0 CHECK (commands IN (0, 1));
UPDATE sources SET commands = 1 WHERE kind = 'whatsapp';
