package kafka

import (
	"context"

	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx"
	"google.golang.org/protobuf/proto"
)

// Producer is the Kafka client requests are produced with. It is created
// before the job engine, so it is closed only after the jobs stopped.
type Producer struct {
	client *kgo.Client
}

func NewProducer(lc fx.Lifecycle, cfg *conf.Config) (*Producer, error) {
	cl, err := commonkafka.NewClient(&cfg.Kafka.Config)
	if err != nil {
		return nil, err
	}
	lc.Append(fx.Hook{
		OnStop: func(context.Context) error {
			cl.Close()
			return nil
		},
	})
	return &Producer{client: cl}, nil
}

// produce sends msg keyed by key and waits until the brokers acknowledged it.
func (p *Producer) produce(ctx context.Context, topic string, key string, msg proto.Message) error {
	return commonkafka.Produce(ctx, p.client, topic, key, msg)
}
