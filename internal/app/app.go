package app

import (
	"cmp"
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"golang.org/x/time/rate"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/notify"
)

const globalRegion = "us-east-1"

func Attributors(ctx context.Context, cfg *config.Config) (map[string]attribution.Attributor, error) {
	if !cfg.Attribution.AWS.Enabled {
		return nil, nil
	}
	limiter := rate.NewLimiter(rate.Limit(1.5), 1)
	out := map[string]attribution.Attributor{}
	for _, s := range cfg.Stacks {
		awsCfg, err := loadAWS(ctx, cfg.Attribution.AWS, s.Env)
		if err != nil {
			return nil, fmt.Errorf("stack %q: %w", s.Name, err)
		}
		client := func(region string) attribution.LookupAPI {
			return cloudtrail.NewFromConfig(awsCfg, func(o *cloudtrail.Options) {
				if region != "" {
					o.Region = region
				}
				if e := cfg.Attribution.AWS.Endpoint; e != "" {
					o.BaseEndpoint = &e
				}
			})
		}
		out[s.Name] = &attribution.AWS{Client: client(""), Global: client(globalRegion), Limiter: limiter}
	}
	return out, nil
}

func loadAWS(ctx context.Context, a config.AWS, env map[string]string) (aws.Config, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if r := cmp.Or(env["AWS_REGION"], env["AWS_DEFAULT_REGION"], a.Region); r != "" {
		opts = append(opts, awsconfig.WithRegion(r))
	}
	if p := env["AWS_PROFILE"]; p != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(p))
	}
	if id, secret := env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"]; id != "" && secret != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(id, secret, env["AWS_SESSION_TOKEN"])))
	}
	return awsconfig.LoadDefaultConfig(ctx, opts...)
}

func Notifier(cfg *config.Config) notify.Notifier {
	var m notify.Multi
	if u := cfg.Notify.Slack.WebhookURL; u != "" {
		m = append(m, &notify.Slack{URL: u})
	}
	if u := cfg.Notify.Webhook.URL; u != "" {
		m = append(m, &notify.Webhook{URL: u})
	}
	if len(m) == 0 {
		return nil
	}
	return m
}
