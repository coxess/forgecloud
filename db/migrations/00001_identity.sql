-- Source of truth: docs/03-database/schema-design.md
-- +goose Up
CREATE TABLE users (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  email text NOT NULL,
  display_name text NOT NULL,
  password_hash text NOT NULL,
  instance_role text NOT NULL CHECK (instance_role IN ('admin', 'member')),
  disabled_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE sessions (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  ip inet,
  user_agent text,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expiry_idx ON sessions (expires_at);

-- Bootstrap, invitation and password reset tokens
CREATE TABLE user_tokens (
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  purpose text NOT NULL CHECK (purpose IN ('bootstrap', 'invitation', 'password_reset')),
  token_hash bytea NOT NULL UNIQUE,
  email text,
  user_id uuid REFERENCES users ON DELETE CASCADE,
  instance_role text CHECK (instance_role IN ('admin', 'member')),
  created_by uuid REFERENCES users,
  expires_at timestamptz NOT NULL,
  used_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE user_tokens;
DROP TABLE sessions;
DROP TABLE users;
