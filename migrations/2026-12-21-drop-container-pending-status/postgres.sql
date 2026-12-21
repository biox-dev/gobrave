-- Container instance status no longer has *_pending relay states.
UPDATE go_container_instance SET status = 'creating' WHERE status = 'create_pending';
UPDATE go_container_instance SET status = 'recreating' WHERE status = 'recreate_pending';
UPDATE go_container_instance SET status = 'stopping' WHERE status = 'stop_pending';
UPDATE go_container_instance SET status = 'starting' WHERE status = 'start_pending';
UPDATE go_container_instance SET status = 'deleting' WHERE status = 'delete_pending';
