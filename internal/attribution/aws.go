package attribution

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"golang.org/x/time/rate"

	"github.com/rikyrism/staterift/internal/drift"
)

type Attribution struct {
	Actor    string    `json:"actor"`
	Event    string    `json:"event"`
	Origin   string    `json:"origin"`
	SourceIP string    `json:"source_ip"`
	Time     time.Time `json:"time"`
}

type Attributor interface {
	Attribute(ctx context.Context, f drift.Finding, since time.Time) (*Attribution, error)
}

type LookupAPI interface {
	LookupEvents(ctx context.Context, in *cloudtrail.LookupEventsInput, opts ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error)
}

type AWS struct {
	Client  LookupAPI
	Global  LookupAPI
	Limiter *rate.Limiter
}

const maxPages = 5

type trailRecord struct {
	UserAgent       string `json:"userAgent"`
	SourceIPAddress string `json:"sourceIPAddress"`
	ReadOnly        any    `json:"readOnly"`
	ErrorCode       string `json:"errorCode"`
	FromConsole     string `json:"sessionCredentialFromConsole"`
	UserIdentity    struct {
		ARN string `json:"arn"`
	} `json:"userIdentity"`
}

func (a *AWS) Attribute(ctx context.Context, f drift.Finding, since time.Time) (*Attribution, error) {
	if !strings.HasPrefix(f.Type, "aws_") {
		return nil, nil
	}
	client := a.Client
	if a.Global != nil && globalServices[service(f.Type)] {
		client = a.Global
	}
	name := f.IDs["name"]
	best, err := a.newest(ctx, client, f, since, "id", "bucket", "arn")
	if best != nil || err != nil || name == "" {
		return best, err
	}
	return a.newest(ctx, client, f, since, "name")
}

func (a *AWS) newest(ctx context.Context, client LookupAPI, f drift.Finding, since time.Time, keys ...string) (*Attribution, error) {
	var best *Attribution
	seen := map[string]bool{}
	for _, key := range keys {
		v := f.IDs[key]
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		got, err := a.lookup(ctx, client, f, v, since)
		if err != nil {
			return nil, err
		}
		if got != nil && (best == nil || got.Time.After(best.Time)) {
			best = got
		}
	}
	return best, nil
}

func (a *AWS) lookup(ctx context.Context, client LookupAPI, f drift.Finding, resource string, since time.Time) (*Attribution, error) {
	in := &cloudtrail.LookupEventsInput{
		LookupAttributes: []types.LookupAttribute{{AttributeKey: types.LookupAttributeKeyResourceName, AttributeValue: aws.String(resource)}},
		StartTime:        aws.Time(since),
		EndTime:          aws.Time(time.Now()),
		MaxResults:       aws.Int32(50),
	}
	for page := 0; page < maxPages; page++ {
		if a.Limiter != nil {
			if err := a.Limiter.Wait(ctx); err != nil {
				return nil, err
			}
		}
		out, err := client.LookupEvents(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, e := range out.Events {
			if !sourceMatches(f, resource, aws.ToString(e.EventSource)) {
				continue
			}
			if got := fromEvent(e); got != nil {
				return got, nil
			}
		}
		if out.NextToken == nil {
			break
		}
		in.NextToken = out.NextToken
	}
	return nil, nil
}

func fromEvent(e types.Event) *Attribution {
	var rec trailRecord
	if err := json.Unmarshal([]byte(aws.ToString(e.CloudTrailEvent)), &rec); err != nil {
		return nil
	}
	if rec.ErrorCode != "" || rec.ReadOnly == true || rec.ReadOnly == "true" {
		return nil
	}
	o := origin(rec.UserAgent)
	if o == "iac" {
		return nil
	}
	if rec.FromConsole == "true" {
		o = "console"
	}
	actor := rec.UserIdentity.ARN
	if actor == "" {
		actor = aws.ToString(e.Username)
	}
	return &Attribution{
		Actor:    actor,
		Event:    aws.ToString(e.EventName),
		Origin:   o,
		SourceIP: rec.SourceIPAddress,
		Time:     aws.ToTime(e.EventTime),
	}
}

func origin(agent string) string {
	a := strings.ToLower(agent)
	switch {
	case strings.Contains(a, "terraform-provider-") || strings.Contains(a, "terraform/") || strings.Contains(a, "opentofu/"):
		return "iac"
	case strings.Contains(a, "console.amazonaws.com") || strings.Contains(a, "s3console") || a == "aws internal" || strings.HasPrefix(a, "signin.amazonaws.com"):
		return "console"
	case strings.HasPrefix(a, "aws-cli/"):
		return "cli"
	case strings.Contains(a, "boto3") || strings.Contains(a, "botocore") || strings.Contains(a, "aws-sdk-"):
		return "sdk"
	}
	return "api"
}
