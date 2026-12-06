-- When someone last used the app, signed in or not; sessions renew themselves for months.
ALTER TABLE users ADD COLUMN last_seen_at INTEGER;
