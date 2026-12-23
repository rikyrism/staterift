package attribution

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"

	"github.com/rikyrism/staterift/internal/drift"
)

type fakeTrail struct {
	byResource map[string][]types.Event
	calls      []string
}

func (f *fakeTrail) LookupEvents(_ context.Context, in *cloudtrail.LookupEventsInput, _ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	name := aws.ToString(in.LookupAttributes[0].AttributeValue)
	f.calls = append(f.calls, name)
	return &cloudtrail.LookupEventsOutput{Events: f.byResource[name]}, nil
}

func event(t *testing.T, name, arn, agent, ip string, at time.Time, readOnly bool) types.Event {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"eventName":       name,
		"userAgent":       agent,
		"sourceIPAddress": ip,
		"readOnly":        readOnly,
		"userIdentity":    map[string]any{"arn": arn},
	})
	if err != nil {
		t.Fatal(err)
	}
	return types.Event{EventSource: aws.String("ec2.amazonaws.com"), EventName: aws.String(name), EventTime: aws.Time(at), CloudTrailEvent: aws.String(string(raw))}
}

func TestAttributeNewestHumanWrite(t *testing.T) {
	now := time.Now()
	trail := &fakeTrail{byResource: map[string][]types.Event{
		"sg-123": {
			event(t, "AuthorizeSecurityGroupIngress", "arn:aws:iam::1:role/ci", "APN/1.0 HashiCorp/1.0 Terraform/1.14.0 terraform-provider-aws/6.0.0", "10.0.0.1", now.Add(-1*time.Minute), false),
			event(t, "DescribeSecurityGroups", "arn:aws:sts::1:assumed-role/admin/alice", "console.amazonaws.com", "1.2.3.4", now.Add(-2*time.Minute), true),
			event(t, "AuthorizeSecurityGroupIngress", "arn:aws:sts::1:assumed-role/admin/alice", "console.amazonaws.com", "1.2.3.4", now.Add(-3*time.Minute), false),
			event(t, "ModifySecurityGroupRules", "arn:aws:iam::1:user/bob", "aws-cli/2.30.0 md/Botocore", "5.6.7.8", now.Add(-10*time.Minute), false),
		},
	}}
	a := &AWS{Client: trail}
	got, err := a.Attribute(context.Background(), drift.Finding{Type: "aws_security_group", IDs: map[string]string{"id": "sg-123"}}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Actor != "arn:aws:sts::1:assumed-role/admin/alice" || got.Event != "AuthorizeSecurityGroupIngress" || got.Origin != "console" || got.SourceIP != "1.2.3.4" {
		t.Fatalf("got %+v", got)
	}
}

func TestAttributeOrigins(t *testing.T) {
	cases := map[string]string{
		"console.amazonaws.com":                    "console",
		"AWS Internal":                             "console",
		"aws-cli/2.30.0 Python/3.12":               "cli",
		"Boto3/1.40.0 md/Botocore":                 "sdk",
		"aws-sdk-go-v2/1.40.0 os/linux":            "sdk",
		"Mozilla/5.0 something":                    "api",
		"OpenTofu/1.13.0 terraform-provider-aws/6": "iac",
	}
	for agent, want := range cases {
		if got := origin(agent); got != want {
			t.Errorf("origin(%q) = %q, want %q", agent, got, want)
		}
	}
}

func TestAttributeNoMatch(t *testing.T) {
	now := time.Now()
	trail := &fakeTrail{byResource: map[string][]types.Event{
		"arn:aws:s3:::logs": {
			event(t, "PutBucketTagging", "arn:aws:iam::1:role/ci", "OpenTofu/1.13.0 terraform-provider-aws/6.0.0", "10.0.0.1", now, false),
		},
	}}
	a := &AWS{Client: trail}
	got, err := a.Attribute(context.Background(), drift.Finding{Type: "aws_s3_bucket", IDs: map[string]string{"id": "logs", "bucket": "logs", "arn": "arn:aws:s3:::logs"}}, now.Add(-time.Hour))
	if err != nil || got != nil {
		t.Fatalf("got %+v err %v", got, err)
	}
	if len(trail.calls) != 2 {
		t.Errorf("expected deduped lookups for logs and arn, got %v", trail.calls)
	}

	got, err = a.Attribute(context.Background(), drift.Finding{Type: "google_compute_instance", IDs: map[string]string{"id": "x"}}, now)
	if err != nil || got != nil {
		t.Fatalf("non-aws got %+v err %v", got, err)
	}
}

func TestAttributeSkipsFailedAndUnrelated(t *testing.T) {
	now := time.Now()
	denied := event(t, "DeleteSecurityGroup", "arn:aws:iam::1:user/eve", "aws-cli/2", "1.1.1.1", now, false)
	denied.CloudTrailEvent = aws.String(`{"errorCode":"Client.UnauthorizedOperation","userAgent":"aws-cli/2","userIdentity":{"arn":"eve"}}`)
	other := event(t, "UpdateService", "arn:aws:iam::1:user/carol", "aws-cli/2", "1.1.1.1", now, false)
	other.EventSource = aws.String("ecs.amazonaws.com")
	trail := &fakeTrail{byResource: map[string][]types.Event{"sg-1": {denied}, "web": {other}}}
	f := drift.Finding{Type: "aws_security_group", IDs: map[string]string{"id": "sg-1", "name": "web"}}
	got, err := (&AWS{Client: trail}).Attribute(context.Background(), f, now.Add(-time.Hour))
	if err != nil || got != nil {
		t.Fatalf("got %+v err %v", got, err)
	}

	trail.byResource["sg-1"] = append(trail.byResource["sg-1"], event(t, "AuthorizeSecurityGroupIngress", "bob", "aws-cli/2", "", now.Add(-time.Minute), false))
	if got, _ = (&AWS{Client: trail}).Attribute(context.Background(), f, now.Add(-time.Hour)); got == nil || got.Actor != "bob" {
		t.Fatalf("got %+v", got)
	}
}

func TestAttributeGlobalService(t *testing.T) {
	regional, global := &fakeTrail{}, &fakeTrail{}
	_, err := (&AWS{Client: regional, Global: global}).Attribute(context.Background(), drift.Finding{Type: "aws_iam_role", IDs: map[string]string{"id": "admin"}}, time.Now())
	if err != nil || len(regional.calls) != 0 || len(global.calls) != 1 {
		t.Fatalf("regional %v global %v err %v", regional.calls, global.calls, err)
	}
}
