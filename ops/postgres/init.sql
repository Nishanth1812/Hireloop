-- Local PostgreSQL compatibility schema for the legacy Supabase foreign keys.
-- Clerk remains the authentication provider; this table is not used for sign-in.
CREATE SCHEMA IF NOT EXISTS auth;
CREATE TABLE IF NOT EXISTS auth.users (
    id uuid PRIMARY KEY,
    email text NOT NULL DEFAULT ''
);
