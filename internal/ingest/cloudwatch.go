package ingest

// CloudWatch alarms delivered by Amazon SNS (HTTPS subscription).
//
// AWS side: create an SNS topic, add the alarm's ALARM / OK (and optionally
// INSUFFICIENT_DATA) actions to it, and subscribe
// https://<public_url>/hooks/<integration>/<token> with protocol HTTPS.
// SNS first sends a SubscriptionConfirmation; Parse returns its
// SubscribeURL as Result.ConfirmURL and the server fetches it with
// ConfirmSubscription. "Raw message delivery" may be on or off: with it on
// the body is the alarm JSON itself.
//
// State mapping: ALARM → trigger (error), INSUFFICIENT_DATA → trigger
// (warning), OK → resolve. Dedup key: AlarmArn, else AlarmName.
// SNS message signatures are not verified; the URL token authenticates.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

const (
	snsTypeHeader       = "x-amz-sns-message-type"
	snsConfirm          = "SubscriptionConfirmation"
	snsUnsubscribe      = "UnsubscribeConfirmation"
	snsNotification     = "Notification"
	confirmTimeout      = 10 * time.Second
	confirmMaxBodyBytes = 64 << 10
)

// snsHostPattern is the only host a SubscribeURL may point at.
var snsHostPattern = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// confirmHostAllowed decides whether a SubscribeURL host may be fetched.
// It is a variable only so tests can reach an httptest server; production
// code never changes it.
var confirmHostAllowed = func(u *url.URL) bool { return snsHostPattern.MatchString(u.Host) }

var arnRegionPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

type cloudwatch struct{ name string }

func newCloudWatch(in config.Integration) (Parser, error) {
	if len(in.Mapping) > 0 {
		return nil, fmt.Errorf("integration %q: type cloudwatch does not take a mapping", in.Name)
	}
	return &cloudwatch{name: in.Name}, nil
}

type snsEnvelope struct {
	Type         string `json:"Type"`
	Message      string `json:"Message"`
	SubscribeURL string `json:"SubscribeURL"`
}

type cwAlarm struct {
	AlarmName        string `json:"AlarmName"`
	AlarmDescription string `json:"AlarmDescription"`
	NewStateValue    string `json:"NewStateValue"`
	NewStateReason   string `json:"NewStateReason"`
	Region           string `json:"Region"`
	AlarmArn         string `json:"AlarmArn"`
	// Set by alarms that notify per contributor (Metrics Insights multiple
	// time series, PromQL, log alarms with BY): one alarm, many incidents.
	ContributorID         string            `json:"AlarmContributorId"`
	ContributorAttributes map[string]string `json:"AlarmContributorAttributes"`
	Trigger               struct {
		MetricName string `json:"MetricName"`
		Namespace  string `json:"Namespace"`
		Dimensions []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"Dimensions"`
	} `json:"Trigger"`
}

// Parse implements Parser.
func (c *cloudwatch) Parse(body []byte, header http.Header) (Result, error) {
	var env snsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return Result{}, errors.New("cloudwatch: body is not an SNS JSON message")
	}
	kind := header.Get(snsTypeHeader)
	if kind != "" && env.Type != "" && kind != env.Type {
		return Result{}, errors.New("cloudwatch: SNS message type header does not match the body")
	}
	if kind == "" {
		kind = env.Type
	}
	switch kind {
	case snsConfirm:
		if _, err := checkConfirmURL(env.SubscribeURL); err != nil {
			return Result{}, err
		}
		return Result{ConfirmURL: env.SubscribeURL}, nil
	case snsUnsubscribe:
		return Result{}, nil
	case snsNotification:
		// With raw message delivery SNS still sends the Notification header,
		// but the body is the alarm itself.
		if env.Message == "" || strings.EqualFold(header.Get("x-amz-sns-rawdelivery"), "true") {
			return c.alarmResult(body)
		}
		return c.alarmResult([]byte(env.Message))
	case "":
		return c.alarmResult(body) // raw message delivery
	}
	return Result{}, errors.New("cloudwatch: unsupported SNS message type")
}

func (c *cloudwatch) alarmResult(msg []byte) (Result, error) {
	var a cwAlarm
	if err := json.Unmarshal(msg, &a); err != nil || (a.AlarmName == "" && a.AlarmArn == "") {
		return Result{}, errors.New("cloudwatch: SNS Message is not a CloudWatch alarm")
	}
	return Result{Events: []model.Event{c.alarmEvent(a)}}, nil
}

func (c *cloudwatch) alarmEvent(a cwAlarm) model.Event {
	ev := model.Event{
		Integration: c.name,
		Source:      typeCloudWatch,
		Title:       clean(joinNonEmpty(" ", a.AlarmName, contributorText(a)), maxTitleRunes),
		Summary:     clean(joinNonEmpty("\n", a.AlarmDescription, a.NewStateReason), maxSummaryRunes),
		Action:      model.ActionTrigger,
		Severity:    model.SeverityError,
		Labels:      alarmLabels(a),
		Links:       addLink(nil, consoleLink(a.AlarmArn, a.AlarmName)),
	}
	switch strings.ToUpper(a.NewStateValue) {
	case "OK":
		ev.Action, ev.Severity = model.ActionResolve, model.SeverityInfo
	case "INSUFFICIENT_DATA":
		ev.Severity = model.SeverityWarning
	}
	key := a.AlarmArn
	if key == "" {
		key = a.AlarmName
	}
	if a.ContributorID != "" {
		// each contributor fires and recovers on its own
		key += "/contributor/" + a.ContributorID
	}
	return finish(ev, key)
}

// contributorText names a contributor in the title, e.g.
// "(TableName=orders)", so incidents of one alarm can be told apart.
func contributorText(a cwAlarm) string {
	if len(a.ContributorAttributes) == 0 {
		if a.ContributorID == "" {
			return ""
		}
		return "(" + a.ContributorID + ")"
	}
	keys := make([]string, 0, len(a.ContributorAttributes))
	for k := range a.ContributorAttributes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + a.ContributorAttributes[k]
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func alarmLabels(a cwAlarm) map[string]string {
	labels := map[string]string{}
	addLabel(labels, "region", a.Region)
	addLabel(labels, "alarm_name", a.AlarmName)
	addLabel(labels, "namespace", a.Trigger.Namespace)
	addLabel(labels, "metric_name", a.Trigger.MetricName)
	for _, d := range a.Trigger.Dimensions {
		addLabel(labels, d.Name, d.Value)
	}
	for k, v := range a.ContributorAttributes {
		addLabel(labels, k, v)
	}
	return labels
}

// consoleLink builds the CloudWatch console URL from an alarm ARN
// (arn:<partition>:cloudwatch:<region>:<account>:alarm:<name>).
func consoleLink(arn, name string) string {
	parts := strings.SplitN(arn, ":", 7)
	if len(parts) != 7 || parts[2] != "cloudwatch" || !arnRegionPattern.MatchString(parts[3]) || name == "" {
		return ""
	}
	host := map[string]string{"aws": "console.aws.amazon.com", "aws-cn": "console.amazonaws.cn"}[parts[1]]
	if host == "" {
		return ""
	}
	return "https://" + host + "/cloudwatch/home?region=" + parts[3] +
		"#alarmsV2:alarm/" + url.PathEscape(name)
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// checkConfirmURL accepts only https://sns.<region>.amazonaws.com[.cn]/...
// so a forged payload cannot make us request an arbitrary URL (SSRF).
// Errors do not echo the URL.
func checkConfirmURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case raw == "" || err != nil:
		return nil, errors.New("cloudwatch: SubscribeURL is missing or invalid")
	case u.Scheme != "https":
		return nil, errors.New("cloudwatch: SubscribeURL must use https")
	case u.User != nil || !confirmHostAllowed(u):
		return nil, errors.New("cloudwatch: SubscribeURL host is not sns.<region>.amazonaws.com")
	}
	return u, nil
}

// ConfirmSubscription fetches an SNS SubscribeURL after checking that it is
// https and on an SNS host; anything else is refused without a request.
// Redirects are not followed. A nil client uses http.DefaultClient's
// settings.
func ConfirmSubscription(ctx context.Context, client *http.Client, rawURL string) error {
	u, err := checkConfirmURL(rawURL)
	if err != nil {
		return err
	}
	c := http.Client{}
	if client != nil {
		c = *client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return errors.New("cloudwatch: build confirm request")
	}
	resp, err := c.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok { // drop the URL: its query holds the token
			err = ue.Err
		}
		return fmt.Errorf("cloudwatch: confirm subscription: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, confirmMaxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("cloudwatch: confirm subscription: HTTP %d", resp.StatusCode)
	}
	return nil
}
