package kms

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/kms/types"
)

// callTimeout bounds every KMS call that arrives with no deadline of its own.
const callTimeout = 10 * time.Second

type awsClient struct{ api *awskms.Client }

// NewAWS builds a Client from the SDK's default credential chain, so IAM roles (IRSA, ECS, EC2)
// work with no key material in the environment. The region comes from AWS_REGION or shared config.
func NewAWS(ctx context.Context) (Client, error) {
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
func NewAWSFromConfig(cfg aws.Config, optFns ...func(*awskms.Options)) Client {
	return &awsClient{api: awskms.NewFromConfig(cfg, optFns...)}
}

func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, callTimeout)
}

func (c *awsClient) Sign(ctx context.Context, in SignInput) ([]byte, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	out, err := c.api.Sign(ctx, &awskms.SignInput{
		KeyId:            aws.String(in.KeyID),
		Message:          in.Message,
		MessageType:      types.MessageType(in.MessageType),
		SigningAlgorithm: types.SigningAlgorithmSpec(in.Algorithm),
	})
	if err != nil {
		return nil, fmt.Errorf("kms:Sign: %w", err)
	}
	return out.Signature, nil
}

func (c *awsClient) GetPublicKey(ctx context.Context, keyID string) (PublicKeyInfo, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	out, err := c.api.GetPublicKey(ctx, &awskms.GetPublicKeyInput{KeyId: aws.String(keyID)})
	if err != nil {
		return PublicKeyInfo{}, fmt.Errorf("kms:GetPublicKey: %w", err)
	}
	info := PublicKeyInfo{KeyID: aws.ToString(out.KeyId), KeySpec: string(out.KeySpec), KeyUsage: string(out.KeyUsage), SPKI: out.PublicKey}
	for _, a := range out.SigningAlgorithms {
		info.SigningAlgorithms = append(info.SigningAlgorithms, string(a))
	}
	return info, nil
}

func (c *awsClient) Decrypt(ctx context.Context, keyID string, ciphertext []byte, ec map[string]string) ([]byte, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	out, err := c.api.Decrypt(ctx, &awskms.DecryptInput{KeyId: aws.String(keyID), CiphertextBlob: ciphertext, EncryptionContext: ec})
	if err != nil {
		return nil, fmt.Errorf("kms:Decrypt: %w", err)
	}
	return out.Plaintext, nil
}

func (c *awsClient) GenerateDataKey(ctx context.Context, keyID string, n int32, ec map[string]string) ([]byte, []byte, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	out, err := c.api.GenerateDataKey(ctx, &awskms.GenerateDataKeyInput{KeyId: aws.String(keyID), NumberOfBytes: aws.Int32(n), EncryptionContext: ec})
	if err != nil {
		return nil, nil, fmt.Errorf("kms:GenerateDataKey: %w", err)
	}
	return out.Plaintext, out.CiphertextBlob, nil
}
