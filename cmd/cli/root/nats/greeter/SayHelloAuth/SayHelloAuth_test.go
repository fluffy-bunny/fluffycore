package SayHelloAuth

import (
	"context"
	"testing"

	di "github.com/fluffy-bunny/fluffy-dozm-di"
	contract_greeter "github.com/fluffy-bunny/fluffycore/cmd/cli/internal/contracts/Greeter"
	internal_shared "github.com/fluffy-bunny/fluffycore/cmd/cli/internal/shared"
	proto_helloworld "github.com/fluffy-bunny/fluffycore/proto/helloworld"
	cobra "github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// nilAccessor mimics GreeterServiceNATSMicroClientAccessor when the NATS client cannot be built.
type nilAccessor struct{}

func (nilAccessor) GetGreeterNATSMicroClient() proto_helloworld.GreeterClient { return nil }

// The accessor returns nil on error and RunE used to call SayHelloAuth on it.
func TestRunE_NilGreeterClientReturnsError(t *testing.T) {
	builder := di.Builder()
	di.AddInstance[oauth2.TokenSource](builder, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}))
	di.AddInstance[contract_greeter.IGreeterNATSMicroClientAccessor](builder, contract_greeter.IGreeterNATSMicroClientAccessor(nilAccessor{}))
	internal_shared.SetBuilder(builder)
	internal_shared.BuildContainer()
	internal_shared.SetContext(context.Background())

	parent := &cobra.Command{Use: "parent"}
	Init(parent)
	cmd := parent.Commands()[0]

	var err error
	require.NotPanics(t, func() { err = cmd.RunE(cmd, nil) })
	require.ErrorIs(t, err, errNoGreeterClient)
}
