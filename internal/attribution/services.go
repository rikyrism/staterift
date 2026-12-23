package attribution

import (
	"strings"

	"github.com/rikyrism/staterift/internal/drift"
)

var serviceByPrefix = map[string]string{
	"alb":        "elasticloadbalancing",
	"ami":        "ec2",
	"cloudwatch": "monitoring",
	"customer":   "ec2",
	"db":         "rds",
	"default":    "ec2",
	"ebs":        "ec2",
	"efs":        "elasticfilesystem",
	"eip":        "ec2",
	"elb":        "elasticloadbalancing",
	"flow":       "ec2",
	"instance":   "ec2",
	"internet":   "ec2",
	"key":        "ec2",
	"launch":     "ec2",
	"lb":         "elasticloadbalancing",
	"nat":        "ec2",
	"network":    "ec2",
	"placement":  "ec2",
	"route":      "ec2",
	"security":   "ec2",
	"sfn":        "states",
	"spot":       "ec2",
	"subnet":     "ec2",
	"volume":     "ec2",
	"vpc":        "ec2",
}

var sameNamed = map[string]bool{
	"acm": true, "apigateway": true, "athena": true, "autoscaling": true, "backup": true,
	"cloudfront": true, "cloudtrail": true, "dynamodb": true, "ec2": true, "ecr": true, "ecs": true,
	"eks": true, "elasticache": true, "glue": true, "iam": true, "kinesis": true, "kms": true,
	"lambda": true, "rds": true, "redshift": true, "route53": true, "s3": true, "secretsmanager": true,
	"sns": true, "sqs": true, "ssm": true, "wafv2": true,
}

var globalServices = map[string]bool{"cloudfront": true, "iam": true, "route53": true}

func service(resourceType string) string {
	t := strings.TrimPrefix(resourceType, "aws_")
	if strings.HasPrefix(t, "cloudwatch_log_") {
		return "logs"
	}
	if strings.HasPrefix(t, "cloudwatch_event_") {
		return "events"
	}
	prefix, _, _ := strings.Cut(t, "_")
	if s, ok := serviceByPrefix[prefix]; ok {
		return s
	}
	if sameNamed[prefix] {
		return prefix
	}
	return ""
}

func sourceMatches(f drift.Finding, resource, source string) bool {
	got := strings.TrimSuffix(source, ".amazonaws.com")
	if got == "tagging" {
		return true
	}
	want := service(f.Type)
	if want == "" {
		return resource != f.IDs["name"]
	}
	return got == want
}
