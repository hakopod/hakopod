-- The queue of deployment notifications is shared by the installation. A
-- project may hold a quarter of it, so that it cannot take the room of others.
-- A project that already holds more keeps its messages and gets no new ones
-- until it is below its share. The last tenth of the queue, and of a project's
-- share on top of it, is for security notifications.
CREATE FUNCTION deployment_notification_room(for_project text, security boolean) RETURNS integer LANGUAGE sql STABLE AS $$
 SELECT LEAST(
  CASE WHEN security THEN 10000 ELSE 9000 END-(SELECT count(*) FROM (SELECT 1 FROM deployment_notification_deliveries WHERE status IN ('pending','sending') LIMIT 10000) q),
  CASE WHEN security THEN 2750 ELSE 2500 END-(SELECT count(*) FROM deployment_notification_deliveries d JOIN deployment_notification_targets t ON t.id=d.target_id
   JOIN applications a ON a.id=t.application_id WHERE d.status IN ('pending','sending') AND a.project=for_project))::integer
$$;
CREATE OR REPLACE FUNCTION queue_deployment_notifications() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE a applications%ROWTYPE; destinations integer;
BEGIN
 IF NEW.status NOT IN ('succeeded','failed','cancelled') OR OLD.status=NEW.status THEN RETURN NEW; END IF;
 SELECT count(*) INTO destinations FROM deployment_notification_targets
 WHERE application_id=NEW.application_id AND enabled AND NEW.status=ANY(events);
 IF destinations=0 THEN RETURN NEW; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('hakopod.deployment.notifications',0));
 SELECT * INTO a FROM applications WHERE id=NEW.application_id;
 IF destinations>deployment_notification_room(a.project,false) THEN
  INSERT INTO deployment_events(deployment_id,type,message) VALUES(NEW.id,'notification_skipped','The deployment notification queue is full for this project; no notification was queued.');
  RETURN NEW;
 END IF;
 INSERT INTO deployment_notification_deliveries(id,target_id,target_revision,payload)
 SELECT NEW.id || '-' || t.id,t.id,t.revision,jsonb_build_object(
  'schema_version',1,'event_id',NEW.id || '-' || t.id,'deployment_id',NEW.id,
  'application_id',a.id,'application_name',a.name,'project',a.project,'environment',a.environment,
  'revision',NEW.revision,'status',NEW.status,'recovery_state',NEW.recovery_state,'occurred_at',now())
 FROM deployment_notification_targets t
 WHERE t.application_id=NEW.application_id AND t.enabled AND NEW.status=ANY(t.events)
 ON CONFLICT(id) DO NOTHING;
 RETURN NEW;
END $$;
