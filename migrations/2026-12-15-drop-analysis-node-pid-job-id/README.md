# Drop `analysis_nodes.pid` / `analysis_nodes.job_id` / `nextflow.job_id`

`types.AnalysisNode.PID` / `AnalysisNode.JobID` and `types.AnalysisWorkflow.JobID`
were never written with real values (only reset to `0` / `""`) and were not read
by any scheduler or stop/recovery path. They are removed from the models; the
old columns are dropped explicitly because GORM `AutoMigrate` never drops columns.

Order: stop the old binary -> run the DDL -> start the new binary.
