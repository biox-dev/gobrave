ALTER TABLE analysis_nodes
  RENAME COLUMN command_md5 TO script_md5;
ALTER TABLE analysis_nodes
  ADD COLUMN IF NOT EXISTS io_schema_md5 VARCHAR(64) NOT NULL DEFAULT '';
