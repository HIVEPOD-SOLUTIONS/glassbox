package main

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Sending through another AWS account. With <CHANNEL>_ASSUME_ROLE_ARN set (EMAIL_ for SES, SMS_ for SNS), the gateway
// signs that channel's AWS calls with short-lived credentials from sts:AssumeRole on that role, so the SES identity or the
// SNS texting setup, quota and production access are the other account's. The server's own role is only used to ask for
// the temporary credentials; nothing secret is stored, and the credentials renew themselves. Everything else (KMS, the
// other channel) stays on the server's account. Each channel has its own role, so one can move without the other.

const awsRoleSessionPrefix = "glassbox-gateway-"

// iamRoleARN accepts the role ARNs of the standard, China and GovCloud partitions.
var iamRoleARN = regexp.MustCompile(`^arn:aws(-cn|-us-gov)?:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)

// roleCredentials returns a cached provider that assumes arn through client. externalID is optional; the other
// account can require it in the role's trust policy as protection against the confused-deputy problem.
func roleCredentials(client stscreds.AssumeRoleAPIClient, arn, externalID, sessionName string) aws.CredentialsProvider {
	p := stscreds.NewAssumeRoleProvider(client, arn, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = sessionName
		if externalID != "" {
			o.ExternalID = aws.String(externalID)
		}
	})
	return aws.NewCredentialsCache(p)
}

// channelAWSConfig loads the default AWS configuration for one channel and applies its optional
// <PREFIX>_AWS_REGION and <PREFIX>_ASSUME_ROLE_ARN / <PREFIX>_ASSUME_ROLE_EXTERNAL_ID settings. prefix is "EMAIL" or "SMS".
// newSTS builds the STS client from the server's own configuration (injected so tests need no network).
func channelAWSConfig(ctx context.Context, getenv func(string) string, prefix string, newSTS func(aws.Config) stscreds.AssumeRoleAPIClient) (aws.Config, error) {
	label := strings.ToLower(prefix)
	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return aws.Config{}, fmt.Errorf("%s: loading AWS config: %w", label, err)
	}
	if awsCfg.Region == "" {
		return aws.Config{}, fmt.Errorf("%s: no AWS region (set AWS_REGION)", label)
	}
	roleVar, extVar := prefix+"_ASSUME_ROLE_ARN", prefix+"_ASSUME_ROLE_EXTERNAL_ID"
	roleARN := strings.TrimSpace(getenv(roleVar))
	externalID := strings.TrimSpace(getenv(extVar))
	if roleARN == "" && externalID != "" {
		return aws.Config{}, fmt.Errorf("%s: %s is set without %s", label, extVar, roleVar)
	}
	if roleARN != "" {
		if !iamRoleARN.MatchString(roleARN) {
			return aws.Config{}, fmt.Errorf("%s: %s is not an IAM role ARN (arn:aws:iam::<12 digit account>:role/<name>)", label, roleVar)
		}
		// STS is asked with the server's own credentials and region; only this channel's calls use the assumed role.
		awsCfg.Credentials = roleCredentials(newSTS(awsCfg), roleARN, externalID, awsRoleSessionPrefix+label)
	}
	// The channel's region can differ from the server's: the other account's identity or SMS setup lives in one region.
	if r := strings.TrimSpace(getenv(prefix + "_AWS_REGION")); r != "" {
		awsCfg.Region = r
	}
	return awsCfg, nil
}

func sesAWSConfig(ctx context.Context, getenv func(string) string, newSTS func(aws.Config) stscreds.AssumeRoleAPIClient) (aws.Config, error) {
	return channelAWSConfig(ctx, getenv, "EMAIL", newSTS)
}

func snsAWSConfig(ctx context.Context, getenv func(string) string, newSTS func(aws.Config) stscreds.AssumeRoleAPIClient) (aws.Config, error) {
	return channelAWSConfig(ctx, getenv, "SMS", newSTS)
}

func realSTS(c aws.Config) stscreds.AssumeRoleAPIClient { return sts.NewFromConfig(c) }

// checkChannelRole fetches the credentials once so a wrong role ARN or trust policy shows up in the log at start
// rather than at the first applicant message. It only warns: messages are secondary and must not stop payouts.
func checkChannelRole(ctx context.Context, cfg aws.Config, roleVar, roleARN string) {
	if roleARN == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		log.Printf("%s: cannot assume %s: %v (messages will fail until the role's trust policy allows this server's role)",
			strings.ToLower(strings.SplitN(roleVar, "_", 2)[0]), roleVar, err)
	}
}
