CREATE TABLE mtls_certs (
    id SERIAL PRIMARY KEY,
    client_key BYTEA NOT NULL,
    server_key BYTEA NOT NULL,
    ca_cert BYTEA NOT NULL,
    cert_chain BYTEA NOT NULL,
    expires_at TIMESTAMP WITH TIME ZONE
);
