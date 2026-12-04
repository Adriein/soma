/*
================================================================================
TABLES
================================================================================
*/

CREATE TABLE IF NOT EXISTS so_users (
    sou_id INTEGER PRIMARY KEY,
    sou_telegram_chat_id INTEGER NOT NULL UNIQUE,
    sou_name TEXT,
    sou_token TEXT,
    sou_token_secret TEXT,
    sou_token_verifier INTEGER,
    sou_date_add DATETIME NOT NULL,
    sou_date_upd DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS so_coach_session (
    socs_id INTEGER PRIMARY KEY,
    socs_slug TEXT NOT NULL,
    socs_chat_id INTEGER NOT NULL,
    socs_state TEXT NOT NULL,
    socs_eval_days INTEGER NOT NULL,
    socs_date_add DATETIME NOT NULL,
    socs_date_upd DATETIME NOT NULL,
    FOREIGN KEY (socs_chat_id) REFERENCES so_users(sou_telegram_chat_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS so_transcript (
    sot_id INTEGER PRIMARY KEY,
    sot_coach_session_id INTEGER NOT NULL,
    sot_text TEXT,
    sot_role TEXT NOT NULL,
    sot_timestamp INTEGER NOT NULL,
    FOREIGN KEY (sot_coach_session_id) REFERENCES so_coach_session(socs_id) ON DELETE CASCADE
);
