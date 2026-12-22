package cloudops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
)

// Metric is a single CloudWatch metric sample.
type Metric struct {
	Name  string
	Value float64
	Unit  string // CloudWatch standard unit, e.g. "Count" or "None"
}

// Ops groups optional low-effort AWS integrations: S3 audit archive, SNS alerts,
// and CloudWatch custom metrics. Each is enabled independently by environment
// variable and degrades to a no-op when unset, so local development is unaffected.
type Ops struct {
	s3     *s3.Client
	sns    *sns.Client
	cw     *cloudwatch.Client
	Bucket string
	Prefix string
	Topic  string
	NS     string
	Region string
}

// NewFromEnv configures the optional integrations from:
//
//	AUDIT_S3_BUCKET              - S3 bucket for raw uploads and run manifests
//	AUDIT_S3_PREFIX              - optional key prefix inside the bucket
//	SNS_TOPIC_ARN                - SNS topic for high-severity anomaly/conservation alerts
//	CLOUDWATCH_METRICS_NAMESPACE - CloudWatch namespace for custom run metrics (e.g. "EcoLedger")
//
// Standard AWS_REGION and the default AWS credential chain (App Runner instance
// role) are used.
func NewFromEnv(ctx context.Context) *Ops {
	bucket := strings.TrimSpace(os.Getenv("AUDIT_S3_BUCKET"))
	topic := strings.TrimSpace(os.Getenv("SNS_TOPIC_ARN"))
	ns := strings.TrimSpace(os.Getenv("CLOUDWATCH_METRICS_NAMESPACE"))
	if bucket == "" && topic == "" && ns == "" {
		return &Ops{}
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		log.Printf("cloudops: failed to load AWS config: %v", err)
		return &Ops{}
	}
	o := &Ops{
		Bucket: bucket,
		Prefix: strings.Trim(strings.TrimSpace(os.Getenv("AUDIT_S3_PREFIX")), "/"),
		Topic:  topic,
		NS:     ns,
		Region: cfg.Region,
	}
	if bucket != "" {
		o.s3 = s3.NewFromConfig(cfg)
	}
	if topic != "" {
		o.sns = sns.NewFromConfig(cfg)
	}
	if ns != "" {
		o.cw = cloudwatch.NewFromConfig(cfg)
	}
	return o
}

// Enabled reports whether at least one optional AWS integration is configured.
func (o *Ops) Enabled() bool {
	return o != nil && (o.s3 != nil || o.sns != nil || o.cw != nil)
}

func (o *Ops) key(k string) string {
	if o.Prefix == "" {
		return k
	}
	return o.Prefix + "/" + k
}

// ArchiveBytes writes raw bytes to S3. It is a no-op when S3 is not configured.
func (o *Ops) ArchiveBytes(ctx context.Context, key, contentType string, data []byte) error {
	if o == nil || o.s3 == nil || o.Bucket == "" {
		return nil
	}
	fullKey := o.key(key)
	_, err := o.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(o.Bucket),
		Key:         aws.String(fullKey),
		ContentType: aws.String(contentType),
		Body:        bytes.NewReader(data),
	})
	if err != nil {
		return fmt.Errorf("s3 put %s: %w", fullKey, err)
	}
	return nil
}

// ArchiveJSON serializes v as indented JSON and uploads it to S3.
func (o *Ops) ArchiveJSON(ctx context.Context, key string, v any) error {
	if o == nil || o.s3 == nil || o.Bucket == "" {
		return nil
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", key, err)
	}
	data = append(data, '\n')
	return o.ArchiveBytes(ctx, key, "application/json", data)
}

// Notify publishes a plain-text alert to SNS. It is a no-op when SNS is not configured.
func (o *Ops) Notify(ctx context.Context, subject, message string) error {
	if o == nil || o.sns == nil || o.Topic == "" {
		return nil
	}
	subject = strings.Join(strings.Fields(subject), " ")
	if len(subject) > 100 {
		subject = subject[:100]
	}
	_, err := o.sns.Publish(ctx, &sns.PublishInput{
		TopicArn: aws.String(o.Topic),
		Subject:  aws.String(subject),
		Message:  aws.String(message),
	})
	if err != nil {
		return fmt.Errorf("sns publish: %w", err)
	}
	return nil
}

// PutMetrics publishes custom metrics to the configured CloudWatch namespace.
// It is a no-op when CloudWatch metrics are not configured.
func (o *Ops) PutMetrics(ctx context.Context, metrics []Metric) error {
	if o == nil || o.cw == nil || o.NS == "" || len(metrics) == 0 {
		return nil
	}
	now := time.Now().UTC()
	datum := make([]cwtypes.MetricDatum, 0, len(metrics))
	for _, m := range metrics {
		d := cwtypes.MetricDatum{
			MetricName: aws.String(m.Name),
			Value:      aws.Float64(m.Value),
			Timestamp:  aws.Time(now),
		}
		if m.Unit != "" {
			d.Unit = cwtypes.StandardUnit(m.Unit)
		}
		datum = append(datum, d)
	}
	// PutMetricData accepts up to 1000 metrics per call; callers send a handful.
	_, err := o.cw.PutMetricData(ctx, &cloudwatch.PutMetricDataInput{
		Namespace:  aws.String(o.NS),
		MetricData: datum,
	})
	if err != nil {
		return fmt.Errorf("cloudwatch put metrics: %w", err)
	}
	return nil
}
