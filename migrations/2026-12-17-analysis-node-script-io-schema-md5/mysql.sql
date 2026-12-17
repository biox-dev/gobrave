ALTER TABLE analysis_nodes
  CHANGE COLUMN command_md5 script_md5 VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE analysis_nodes
  ADD COLUMN io_schema_md5 VARCHAR(64) NOT NULL DEFAULT '';
