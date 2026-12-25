ALTER TABLE sent_messages
    ADD COLUMN model_input text NOT NULL DEFAULT '',
    ADD COLUMN model_input_line text NOT NULL DEFAULT '';
