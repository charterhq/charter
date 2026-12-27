-- +goose Up
-- A key pasted into a conversation was hidden in its text and stayed in the payload of the run, which says the same words.
-- The payload gets the words the conversation keeps.
SET LOCAL charter.mode = 'system';
UPDATE runs SET envelope = jsonb_set(envelope, '{payload,text}', envelope -> 'conversation' -> 'text')
WHERE envelope -> 'payload' ? 'text' AND envelope -> 'conversation' ? 'text'
  AND envelope -> 'payload' -> 'text' IS DISTINCT FROM envelope -> 'conversation' -> 'text';

-- +goose Down
SELECT 1;
