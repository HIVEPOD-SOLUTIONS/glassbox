package secrets

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// callTimeout bounds every Secrets Manager call that arrives with no deadline of its own.
const callTimeout = 10 * time.Second

type awsStore struct{ api *secretsmanager.Client }

// NewAWS builds a Store from the SDK's default credential chain (IRSA, ECS or EC2 role, ...), so no
// credentials need to be in the environment. The region comes from AWS_REGION or shared config.
func NewAWS(ctx context.Context) (Store, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("AWS region is not set: set AWS_REGION")
	}
	return NewAWSFromConfig(cfg), nil
}

// NewAWSFromConfig wraps an explicit SDK config (and per-client options, e.g. a test endpoint).
func NewAWSFromConfig(cfg aws.Config, optFns ...func(*secretsmanager.Options)) Store {
	return &awsStore{api: secretsmanager.NewFromConfig(cfg, optFns...)}
}

// GetSecretString reads the AWSCURRENT version (the API's default when no stage is given). A binary
// secret is refused: every Glassbox secret is text.
func (s *awsStore) GetSecretString(ctx context.Context, id string) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	out, err := s.api.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
	if err != nil {
		return "", fmt.Errorf("secretsmanager:GetSecretValue: %w", err)
	}
	if out.SecretString == nil {
		return "", errors.New("secretsmanager:GetSecretValue: the secret has no string value (binary secrets are not supported)")
	}
	return *out.SecretString, nil
}
