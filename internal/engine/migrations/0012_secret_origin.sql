-- Existing envelopes stay unbound until the operator explicitly rebinds them.
ALTER TABLE arclet_core.secrets ADD COLUMN provider_origin text COLLATE "C"
  CHECK (octet_length(provider_origin) BETWEEN 1 AND 267);
