package app

import (
	"context"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"golang.org/x/time/rate"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/notify"
)

func Attributor(ctx context.Context, cfg *config.Config) (attribution.Attributor, error) {
	a := cfg.Attribution.AWS
	if !a.Enabled {
		return nil, nil
	}
	var opts []func(*awsconfig.LoadOptions) error
	if a.Region != "" {
		opts = append(opts, awsconfig.WithRegion(a.Region))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	client := cloudtrail.NewFromConfig(awsCfg, func(o *cloudtrail.Options) {
		if a.Endpoint != "" {
			o.BaseEndpoint = &a.Endpoint
		}
	})
	return &attribution.AWS{Client: client, Limiter: rate.NewLimiter(rate.Limit(1.5), 1)}, nil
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
