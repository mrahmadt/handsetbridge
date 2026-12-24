package gateway

import "fmt"

// Version 10 adds WhatsApp as a channel next to SMS. A phone's WhatsApp
// account is a device_sims row with sim_key 'whatsapp' and a "wa_" sim_id.
// Webhook triggers are recreated so that all-phones and whole-phone scopes,
// which never include WhatsApp, cannot queue WhatsApp events.
func schemaV10Statements() []string {
	const smsScope = `(t.scope_json IS NULL OR EXISTS (SELECT 1 FROM json_each(t.scope_json) s
				WHERE s.value->>'device_id'=%[1]s.device_id AND
				(coalesce(s.value->>'sim_id','')='' OR s.value->>'sim_id'=%[1]s.sim_id)))`
	const exactScope = `EXISTS (SELECT 1 FROM json_each(t.scope_json) s
				WHERE s.value->>'device_id'=%[1]s.device_id AND s.value->>'sim_id'=%[1]s.sim_id)`
	return []string{
		`ALTER TABLE vault.messages ADD COLUMN channel TEXT NOT NULL DEFAULT 'sms'
			CHECK(channel IN ('sms', 'whatsapp'))`,
		`ALTER TABLE vault.messages ADD COLUMN chat_title TEXT`,
		`ALTER TABLE vault.messages ADD COLUMN sender_name TEXT`,
		`ALTER TABLE vault.send_commands ADD COLUMN channel TEXT NOT NULL DEFAULT 'sms'
			CHECK(channel IN ('sms', 'whatsapp'))`,
		`ALTER TABLE vault.devices ADD COLUMN whatsapp_sending_enabled INTEGER NOT NULL DEFAULT 0`,
		`DROP TRIGGER vault.webhook_incoming`,
		`CREATE TRIGGER vault.webhook_incoming AFTER INSERT ON messages
		WHEN NEW.direction='incoming' AND EXISTS(SELECT 1 FROM webhooks WHERE incoming) BEGIN
			INSERT INTO webhook_outbox(key_id,device_id,sim_id,kind,occurred_at,data)
			SELECT t.key_id,NEW.device_id,NEW.sim_id,
				CASE NEW.channel WHEN 'whatsapp' THEN 'whatsapp.received' ELSE 'sms.received' END,NEW.occurred_at,
				json_patch(json_object('message_id',NEW.message_id,'sender',NEW.address_original),
					json_object('chat_title',NEW.chat_title,'sender_name',NEW.sender_name,
						'body',CASE WHEN t.bodies THEN NEW.body END))
			FROM webhook_targets t JOIN devices d ON d.user_id=t.user_id AND d.device_id=NEW.device_id
			WHERE t.user_id=NEW.user_id AND t.incoming AND t.metadata AND d.sync_state NOT IN ('revoked','restore-required')
			AND julianday(NEW.occurred_at)>=julianday(t.since)
			AND (d.paired_at IS NULL OR julianday(NEW.occurred_at)>=julianday(d.paired_at))
			AND (NEW.channel='sms' AND ` + fmt.Sprintf(smsScope, "NEW") + `
				OR NEW.channel='whatsapp' AND ` + fmt.Sprintf(exactScope, "NEW") + `);
		END`,
		`DROP TRIGGER vault.webhook_status`,
		`CREATE TRIGGER vault.webhook_status AFTER INSERT ON send_command_history
		WHEN EXISTS(SELECT 1 FROM webhooks WHERE statuses) BEGIN
			INSERT INTO webhook_outbox(key_id,device_id,sim_id,kind,occurred_at,data)
			SELECT t.key_id,c.device_id,c.sim_id,'send.status_changed',NEW.at,
				json_patch(json_object('command_id',NEW.command_id,'channel',c.channel,'state',NEW.state,'transition_index',NEW.transition_index),
					json_object('reason',NEW.reason,'recipient',CASE WHEN t.metadata THEN c.recipient END,
						'body',CASE WHEN t.metadata AND t.bodies THEN c.message_text END))
			FROM send_commands c JOIN webhook_targets t ON t.key_id=c.key_id AND t.user_id=c.user_id AND t.client_id=c.client_id
			JOIN devices d ON d.user_id=c.user_id AND d.device_id=c.device_id
			WHERE c.command_id=NEW.command_id AND t.statuses AND t.can_send AND d.sync_state NOT IN ('revoked','restore-required')
			AND (c.channel='sms' AND ` + fmt.Sprintf(smsScope, "c") + `
				OR c.channel='whatsapp' AND ` + fmt.Sprintf(exactScope, "c") + `);
		END`,
	}
}
