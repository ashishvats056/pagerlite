package ingest

import (
	"encoding/json"
	"testing"

	"pagerlite/internal/model"
)

// snsBody wraps an alarm message in an SNS notification envelope.
func snsBody(t *testing.T, alarm map[string]any) []byte {
	t.Helper()
	msg, err := json.Marshal(alarm)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{
		"Type": "Notification", "MessageId": "m-1",
		"TopicArn": "arn:aws:sns:us-east-1:123456789012:pagerlite-alarms", "Message": string(msg),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Alarms with contributors notify once per contributor; each must be its
// own incident, or the first contributor to recover would resolve them all.
func TestCloudWatchContributors(t *testing.T) {
	const arn = "arn:aws:cloudwatch:us-east-1:123456789012:alarm:DynamoDBInsightsAlarm"
	alarm := func(state, id, table string) map[string]any {
		return map[string]any{
			"AlarmName": "DynamoDBInsightsAlarm", "NewStateValue": state, "AlarmArn": arn,
			"Region": "US East (N. Virginia)", "AlarmContributorId": id,
			"AlarmContributorAttributes": map[string]string{"TableName": table},
		}
	}
	p := mustBuild(t, "cloudwatch", nil)
	parse := func(a map[string]any) model.Event {
		t.Helper()
		res, err := p.Parse(snsBody(t, a), snsHeader("Notification"))
		if err != nil || len(res.Events) != 1 {
			t.Fatalf("events=%d err=%v", len(res.Events), err)
		}
		if err := res.Events[0].Validate(); err != nil {
			t.Fatal(err)
		}
		return res.Events[0]
	}
	orders := parse(alarm("ALARM", "6d442278dba546f6", "orders"))
	carts := parse(alarm("ALARM", "1d502278dcd546a1", "carts"))
	ordersOK := parse(alarm("OK", "6d442278dba546f6", "orders"))

	if orders.DedupKey == carts.DedupKey {
		t.Errorf("two contributors share the dedup key %q", orders.DedupKey)
	}
	if ordersOK.Action != model.ActionResolve || ordersOK.DedupKey != orders.DedupKey {
		t.Errorf("recovery of orders: action=%s key=%q, want resolve of %q", ordersOK.Action, ordersOK.DedupKey, orders.DedupKey)
	}
	if orders.Title != "DynamoDBInsightsAlarm (TableName=orders)" {
		t.Errorf("title = %q", orders.Title)
	}
	if orders.Labels["TableName"] != "orders" || orders.Labels["alarm_name"] != "DynamoDBInsightsAlarm" {
		t.Errorf("labels = %v", orders.Labels)
	}

	plain := parse(map[string]any{"AlarmName": "a", "NewStateValue": "ALARM", "AlarmArn": arn})
	if plain.DedupKey != arn || plain.Title != "a" {
		t.Errorf("standard alarm changed: key=%q title=%q", plain.DedupKey, plain.Title)
	}
	idOnly := parse(map[string]any{"AlarmName": "a", "NewStateValue": "ALARM", "AlarmArn": arn, "AlarmContributorId": "x1"})
	if idOnly.Title != "a (x1)" || idOnly.DedupKey != arn+"/contributor/x1" {
		t.Errorf("contributor without attributes: key=%q title=%q", idOnly.DedupKey, idOnly.Title)
	}
}
