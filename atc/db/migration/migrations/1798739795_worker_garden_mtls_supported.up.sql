ALTER TABLE workers ADD COLUMN IF NOT EXISTS garden_mtls_supported boolean NOT NULL DEFAULT false;
