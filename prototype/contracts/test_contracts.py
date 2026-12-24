import copy
import json
from pathlib import Path
import unittest

from jsonschema import Draft202012Validator


ROOT = Path(__file__).resolve().parents[2] / "docs" / "phase-1"
DOMAIN = json.loads((ROOT / "domain.schema.json").read_text())
TOOLS = {
    tool["name"]: tool["inputSchema"]
    for tool in json.loads((ROOT / "mcp-tools.json").read_text())["tools"]
}


class ContractTests(unittest.TestCase):
    def test_schemas_conform_to_draft_2020_12(self):
        for schema in [DOMAIN, *TOOLS.values()]:
            Draft202012Validator.check_schema(schema)

    def test_body_redaction_is_required_for_messages_and_events(self):
        message = {
            "message_id": "msg_fixture", "user_id": "user_fixture",
            "device_id": "device_fixture", "sim_id": None,
            "conversation_id": "conversation_fixture",
            "address_original": "synthetic-address", "direction": "incoming",
            "occurred_at": "2026-12-10T00:00:00Z", "read": False,
            "body_access": "not_granted", "source": "provider",
        }
        event = {
            "schema_version": "1", "event_id": "event_fixture",
            "delivery_id": "delivery_fixture", "type": "sms.received",
            "user_id": "user_fixture", "device_id": "device_fixture",
            "sim_id": None, "occurred_at": "2026-12-10T00:00:00Z",
            "recorded_at": "2026-12-10T00:00:01Z", "delayed": False,
            "data": {"message_id": "msg_fixture", "direction": "incoming",
                     "body_access": "not_granted"},
        }
        validator = Draft202012Validator(DOMAIN)
        for original in [message, event]:
            for access in ["not_granted", "filtered"]:
                value = copy.deepcopy(original)
                payload = value.get("data", value)
                payload["body_access"] = access
                self.assertTrue(validator.is_valid(value))
                payload["body"] = "synthetic sensitive text"
                self.assertFalse(validator.is_valid(value))
                payload["body_access"] = "granted"
                self.assertTrue(validator.is_valid(value))

    def test_send_requires_explicit_queue_authority_sim_and_expiry(self):
        validator = Draft202012Validator(TOOLS["handsetbridge_send_sms"])
        intent = {
            "device_id": "device_fixture", "sim_id": "sim_fixture",
            "recipient": "synthetic-address", "text": "synthetic message",
            "allow_queue": False,
        }
        self.assertTrue(validator.is_valid(intent))
        for missing in ["device_id", "sim_id", "allow_queue"]:
            value = {k: v for k, v in intent.items() if k != missing}
            self.assertFalse(validator.is_valid(value))
        self.assertFalse(validator.is_valid(dict(intent, sim_id=None)))
        self.assertFalse(validator.is_valid(dict(intent, allow_queue=True)))
        self.assertTrue(validator.is_valid(dict(
            intent, allow_queue=True, expires_at="2026-12-10T00:05:00Z"
        )))
        self.assertFalse(validator.is_valid(dict(intent, user_id="another_user")))

    def test_bounds_and_unknown_fields_are_rejected(self):
        validator = Draft202012Validator(TOOLS["handsetbridge_search_messages"])
        self.assertTrue(validator.is_valid({"query": "synthetic", "limit": 200}))
        for value in [
            {"query": "synthetic", "limit": 201},
            {"query": "synthetic", "limit": 0},
            {"query": ""},
            {"query": "synthetic", "user_id": "another_user"},
        ]:
            self.assertFalse(validator.is_valid(value))
        send = Draft202012Validator(TOOLS["handsetbridge_send_sms"])
        intent = {
            "device_id": "device_fixture", "sim_id": "sim_fixture",
            "recipient": "synthetic-address", "text": "synthetic",
            "allow_queue": False,
        }
        self.assertFalse(send.is_valid(dict(intent, wait_ms=10001)))
        self.assertFalse(send.is_valid(dict(intent, text="x" * 4097)))


if __name__ == "__main__":
    unittest.main()
