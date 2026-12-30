package accounts

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

func TestIsEmpty(t *testing.T) {
	t.Parallel()
	var c *Credentials
	if !c.IsEmpty() {
		t.Fatalf("expected: %v but received: %v", true, c.IsEmpty())
	}
	c = new(Credentials)
	if !c.IsEmpty() {
		t.Fatalf("expected: %v but received: %v", true, c.IsEmpty())
	}

	c.SubAccount = "woow"
	if c.IsEmpty() {
		t.Fatalf("expected: %v but received: %v", false, c.IsEmpty())
	}
}

func TestParseCredentialsMetadata(t *testing.T) {
	t.Parallel()
	_, err := ParseCredentialsMetadata(t.Context(), nil)
	require.ErrorIs(t, err, errMetaDataIsNil)

	_, err = ParseCredentialsMetadata(t.Context(), metadata.MD{})
	require.NoError(t, err)

	ctx := metadata.AppendToOutgoingContext(t.Context(),
		string(ContextCredentialsFlag), "wow", string(ContextCredentialsFlag), "wow2")
	nortyMD, _ := metadata.FromOutgoingContext(ctx)

	_, err = ParseCredentialsMetadata(t.Context(), nortyMD)
	require.ErrorIs(t, err, errInvalidCredentialMetaDataLength)

	checkRefused := func(t *testing.T, pairs string, fields int) {
		t.Helper()
		_, err := ParseCredentialsMetadata(t.Context(), metadata.Pairs(string(ContextCredentialsFlag), pairs))
		require.ErrorIs(t, err, errMissingInfo, "ParseCredentialsMetadata must refuse a malformed pair")
		assert.EqualError(t, err, fmt.Sprintf("%s received %d fields, expected 2; a pair is name:value, with no colon or comma in the value", errMissingInfo, fields), "the error should count the fields of the pair it refuses and say what a pair is")
	}
	checkRefused(t, "brokenstring", 1)

	t.Run("value with a colon", func(t *testing.T) {
		t.Parallel()
		checkRefused(t, "key:superkey,clientid:demo:two", 3)
	})
	t.Run("value with a comma", func(t *testing.T) {
		t.Parallel()
		checkRefused(t, "key:superkey,clientid:demo,two,pemkey:superpem", 1)
	})

	beforeCreds := Credentials{
		Key:             "superkey",
		Secret:          "supersecret",
		SubAccount:      "supersub",
		ClientID:        "superclient",
		PEMKey:          "superpem",
		OneTimePassword: "superOneTimePasssssss",
	}

	sent := beforeCreds // a copy, so that GetMetaData can't change what is expected back
	flag, outGoing := sent.GetMetaData()
	ctx = metadata.AppendToOutgoingContext(t.Context(), flag, outGoing)
	lovelyMD, _ := metadata.FromOutgoingContext(ctx)

	ctx, err = ParseCredentialsMetadata(t.Context(), lovelyMD)
	require.NoError(t, err)

	store, ok := ctx.Value(ContextCredentialsFlag).(*ContextCredentialsStore)
	if !ok {
		t.Fatal("should have processed")
	}

	assert.Equal(t, &beforeCreds, store.Get(), "every credential should be read back as it was sent")

	// subaccount override
	subaccount := Credentials{
		SubAccount: "supersub",
	}

	flag, outGoing = subaccount.GetMetaData()
	ctx = metadata.AppendToOutgoingContext(t.Context(), flag, outGoing)
	lovelyMD, _ = metadata.FromOutgoingContext(ctx)

	ctx, err = ParseCredentialsMetadata(t.Context(), lovelyMD)
	require.NoError(t, err)

	sa, ok := ctx.Value(ContextSubAccountFlag).(string)
	if !ok {
		t.Fatal("should have processed")
	}

	if sa != "supersub" {
		t.Fatal("unexpected value")
	}
}

func TestGetInternal(t *testing.T) {
	t.Parallel()
	flag, store := (&Credentials{}).getInternal()
	if flag != "" {
		t.Fatal("unexpected value")
	}
	if store != nil {
		t.Fatal("unexpected value")
	}
	flag, store = (&Credentials{Key: "wow"}).getInternal()
	if flag != ContextCredentialsFlag {
		t.Fatal("unexpected value")
	}
	if store == nil {
		t.Fatal("unexpected value")
	}
	if store.Get().Key != "wow" {
		t.Fatal("unexpected value")
	}
}

func TestString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		creds Credentials
		exp   string
	}{
		{name: "unset", exp: "Key:[...] SubAccount:[] ClientID:[]"},
		{name: "no client ID", creds: Credentials{Key: "12345678910111234", SubAccount: "sub"}, exp: "Key:[1234567891011123...] SubAccount:[sub] ClientID:[]"},
		{name: "client ID", creds: Credentials{Key: "12345678910111234", SubAccount: "sub", ClientID: "client"}, exp: "Key:[1234567891011123...] SubAccount:[sub] ClientID:[REDACTED]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.creds.String(), "String should only show whether a client ID is set")
		})
	}
}

func TestCredentialsEqual(t *testing.T) {
	t.Parallel()
	var this, that *Credentials
	if this.Equal(that) {
		t.Fatal("unexpected value")
	}
	this = &Credentials{}
	if this.Equal(that) {
		t.Fatal("unexpected value")
	}
	that = &Credentials{Key: "1337"}
	if this.Equal(that) {
		t.Fatal("unexpected value")
	}
	this.Key = "1337"
	if !this.Equal(that) {
		t.Fatal("unexpected value")
	}
	this.ClientID = "1337"
	if this.Equal(that) {
		t.Fatal("unexpected value")
	}
	that.ClientID = "1337"
	if !this.Equal(that) {
		t.Fatal("unexpected value")
	}
	this.SubAccount = "someSub"
	if this.Equal(that) {
		t.Fatal("unexpected value")
	}
	that.SubAccount = "someSub"
	if !this.Equal(that) {
		t.Fatal("unexpected value")
	}
}
