package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
)

const jobDateFlags = " --start_date=2026-01-02 03:04:05 --end_date=2026-02-03 04:05:06"

// addJobTest adds the flags and request fields which every type of job takes to the job's own
func addJobTest(jobType, flags string, want *gctrpc.UpsertDataHistoryJobRequest) commandTest {
	want.Exchange, want.Asset, want.Pair, want.Nickname, want.PrerequisiteJobNickname = "Binance", "spot", btcUSD, "job", "first"
	want.StartDate, want.EndDate, want.Interval = startDate, endDate, int64(time.Minute)
	want.MaxRetryAttempts, want.BatchSize, want.RequestSizeLimit = 4, 5, 6
	return commandTest{
		args: "datahistory addjob " + jobType + " --exchange=Binance --asset=spot --pair=BTC-USD --nickname=job --prerequisite_job_nickname=first" + jobDateFlags +
			" --interval=60 --max_retry_attempts=4 --batch_size=5 --request_size_limit=6 --upsert " + flags,
		method:       "UpsertDataHistoryJob",
		want:         want,
		serverChecks: []string{"start after end"},
	}
}

var dataHistoryCommandTests = []commandTest{
	{
		args:   "datahistory getactivejobs",
		method: "GetActiveDataHistoryJobs",
		want:   &gctrpc.GetInfoRequest{},
	},
	{
		args:   "datahistory getajob --id=7",
		method: "GetDataHistoryJobDetails",
		want:   &gctrpc.GetDataHistoryJobDetailsRequest{Id: "7"},
	},
	{
		args:   "datahistory getjobwithdetailedresults --nickname=job",
		method: "GetDataHistoryJobDetails",
		want:   &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "job", FullDetails: true},
	},
	{
		args:   "datahistory deletejob --id=7",
		method: "SetDataHistoryJobStatus",
		want:   &gctrpc.SetDataHistoryJobStatusRequest{Id: "7", Status: 3},
	},
	{
		args:   "datahistory pausejob --id=7",
		method: "SetDataHistoryJobStatus",
		want:   &gctrpc.SetDataHistoryJobStatusRequest{Id: "7", Status: 5},
	},
	{
		args:   "datahistory unpausejob --nickname=job",
		method: "SetDataHistoryJobStatus",
		want:   &gctrpc.SetDataHistoryJobStatusRequest{Nickname: "job"},
	},
}

func TestDataHistoryCommands(t *testing.T) {
	testCommands(t, dataHistoryCommandTests)
}

var getDataHistoryJobsBetweenTests = []commandTest{
	{
		args:   "datahistory getjobsbetweendates" + jobDateFlags,
		method: "GetDataHistoryJobsBetween",
		want:   &gctrpc.GetDataHistoryJobsBetweenRequest{StartDate: startDate, EndDate: endDate},
	},
}

func TestGetDataHistoryJobsBetween(t *testing.T) {
	testCommands(t, getDataHistoryJobsBetweenTests)
}

var upsertDataHistoryJobTests = []commandTest{
	addJobTest("savecandles", "--overwrite_existing_data", &gctrpc.UpsertDataHistoryJobRequest{OverwriteExistingData: true}),
	addJobTest("savetrades", "--overwrite_existing_data", &gctrpc.UpsertDataHistoryJobRequest{DataType: 1, OverwriteExistingData: true}),
	addJobTest("converttrades", "--overwrite_existing_data", &gctrpc.UpsertDataHistoryJobRequest{DataType: 2, OverwriteExistingData: true}),
	addJobTest("convertcandles", "--overwrite_existing_data --conversion_interval=120", &gctrpc.UpsertDataHistoryJobRequest{DataType: 3, OverwriteExistingData: true, ConversionInterval: int64(2 * time.Minute)}),
	addJobTest("validatecandles", "--comparison_decimal_places=7 --intolerance_percentage=0.5 --replace_on_issue", &gctrpc.UpsertDataHistoryJobRequest{DataType: 4, DecimalPlaceComparison: 7, IssueTolerancePercentage: 0.5, ReplaceOnIssue: true}),
	addJobTest("secondaryvalidatecandles", "--comparison_decimal_places=7 --intolerance_percentage=0.5 --secondary_exchange=OKX", &gctrpc.UpsertDataHistoryJobRequest{DataType: 5, DecimalPlaceComparison: 7, IssueTolerancePercentage: 0.5, SecondaryExchangeName: "OKX"}),
	{
		name:   "datahistory addjob savecandles without upsert",
		args:   "datahistory addjob savecandles --exchange=Binance --asset=spot --pair=BTC-USD --nickname=job" + jobDateFlags + " --interval=60",
		method: "UpsertDataHistoryJob",
		want: &gctrpc.UpsertDataHistoryJobRequest{
			Exchange: "Binance", Asset: "spot", Pair: btcUSD, Nickname: "job", StartDate: startDate, EndDate: endDate, Interval: int64(time.Minute),
			RequestSizeLimit: 500, MaxRetryAttempts: 3, BatchSize: 3, InsertOnly: true,
		},
		serverChecks: []string{"start after end"},
	},
}

func TestUpsertDataHistoryJob(t *testing.T) {
	testCommands(t, upsertDataHistoryJobTests)
}

var getDataHistoryJobSummaryTests = []commandTest{
	{
		args:   "datahistory getjobstatussummary --nickname=job",
		method: "GetDataHistoryJobSummary",
		want:   &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "job"},
	},
}

func TestGetDataHistoryJobSummary(t *testing.T) {
	testCommands(t, getDataHistoryJobSummaryTests)

	// RunContext writes urfave/cli's package-level help flag, so this case doesn't run in parallel
	t.Run("without a nickname", func(t *testing.T) {
		err := testApp().RunContext(t.Context(), []string{"gctcli", "datahistory", "getjobstatussummary"})
		assert.ErrorContains(t, err, `"nickname" not set`, "command should name the missing flag")
	})
}

var setPrerequisiteJobTests = []commandTest{
	{
		args:   "datahistory updateprerequisite --nickname=job --prerequisite_job_nickname=first",
		method: "UpdateDataHistoryJobPrerequisite",
		want:   &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{Nickname: "job", PrerequisiteJobNickname: "first"},
	},
	{
		args:   "datahistory removeprerequisite --nickname=job",
		method: "UpdateDataHistoryJobPrerequisite",
		want:   &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{Nickname: "job"},
	},
}

func TestSetPrerequisiteJob(t *testing.T) {
	testCommands(t, setPrerequisiteJobTests)

	// RunContext writes urfave/cli's package-level help flag, so the cases below run in order
	for _, tc := range []struct {
		name    string
		args    []string
		missing string
	}{
		{name: "update without a nickname", args: []string{"updateprerequisite", "--prerequisite_job_nickname=first"}, missing: "nickname"},
		{name: "update without a prerequisite", args: []string{"updateprerequisite", "--nickname=job"}, missing: "prerequisite_job_nickname"},
		{name: "remove without a nickname", args: []string{"removeprerequisite"}, missing: "nickname"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := testApp().RunContext(t.Context(), append([]string{"gctcli", "datahistory"}, tc.args...))
			assert.ErrorContains(t, err, `"`+tc.missing+`" not set`, "command should name the missing flag")
		})
	}
	t.Run("update with an empty prerequisite", func(t *testing.T) {
		// The server removes a job's prerequisite when it is sent an empty one
		err := testApp().RunContext(t.Context(), []string{"gctcli", "datahistory", "updateprerequisite", "--nickname=job", "--prerequisite_job_nickname="})
		assert.ErrorIs(t, err, errPrerequisiteRequired, "command should return the expected error")
	})
}

// testHelpWithoutFlags can't run in parallel, as app.Run writes urfave/cli's package-level help flag
func testHelpWithoutFlags(t *testing.T, command string) {
	t.Helper()
	var help strings.Builder
	app := &cli.App{Writer: &help, Commands: []*cli.Command{dataHistoryCommands}}
	assert.NoError(t, app.Run([]string{"gctcli", "datahistory", command}), "command should not error")
	assert.Contains(t, help.String(), "--id value", "command should show the ID flag")
	assert.Contains(t, help.String(), "--nickname value", "command should show the nickname flag")
}

func TestGetDataHistoryJob(t *testing.T) {
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
	tests := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "by ID", args: []string{"--id", "job-id"}, wantErr: os.ErrNotExist},
		{name: "by nickname", args: []string{"--nickname", "job-name"}, wantErr: os.ErrNotExist},
		{name: "both identifiers", args: []string{"--id", "job-id", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "both identifiers with empty ID", args: []string{"--id", "", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "both identifiers with empty nickname", args: []string{"--id", "job-id", "--nickname", ""}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "empty ID", args: []string{"--id", ""}, wantErr: errDataHistoryJobIdentifierRequired},
		{name: "empty nickname", args: []string{"--nickname", ""}, wantErr: errDataHistoryJobIdentifierRequired},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app := &cli.App{Commands: []*cli.Command{dataHistoryCommands}}
			args := append([]string{"gctcli", "datahistory", "getajob"}, tc.args...)
			require.ErrorIs(t, app.Run(args), tc.wantErr)
		})
	}

	t.Run("without flags", func(t *testing.T) { testHelpWithoutFlags(t, "getajob") })
}

func TestDataHistoryJobRequest(t *testing.T) {
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
	tests := []struct {
		name        string
		commandName string
		args        []string
		want        *gctrpc.GetDataHistoryJobDetailsRequest
		wantErr     error
	}{
		{name: "by ID", commandName: "getajob", args: []string{"--id", "job-id"}, want: &gctrpc.GetDataHistoryJobDetailsRequest{Id: "job-id"}},
		{name: "by nickname", commandName: "getajob", args: []string{"--nickname", "job-name"}, want: &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "job-name"}},
		{name: "detailed results", commandName: "getjobwithdetailedresults", args: []string{"--nickname", "job-name"}, want: &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "job-name", FullDetails: true}},
		{name: "both identifiers", commandName: "getajob", args: []string{"--id", "job-id", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "empty identifier", commandName: "getajob", args: []string{"--id", ""}, wantErr: errDataHistoryJobIdentifierRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got *gctrpc.GetDataHistoryJobDetailsRequest
			command := &cli.Command{Name: tc.commandName, Flags: specificJobSubCommands, Action: func(c *cli.Context) error {
				var err error
				got, err = dataHistoryJobRequest(c)
				return err
			}}
			app := &cli.App{Commands: []*cli.Command{command}}
			err := app.Run(append([]string{"gctcli", tc.commandName}, tc.args...))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "request builder must reject invalid identifiers")
				return
			}
			require.NoError(t, err, "request builder must accept a valid identifier")
			assert.Equal(t, tc.want, got, "request should use the selected identifier")
		})
	}
}

func TestDataHistoryJobIdentifier(t *testing.T) {
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
	tests := []struct {
		name         string
		args         []string
		wantID       string
		wantNickname string
		wantErr      error
	}{
		{name: "ID", args: []string{"--id", "job-id"}, wantID: "job-id"},
		{name: "nickname", args: []string{"--nickname", "job-name"}, wantNickname: "job-name"},
		{name: "missing", wantErr: errDataHistoryJobIdentifierRequired},
		{name: "empty ID", args: []string{"--id", ""}, wantErr: errDataHistoryJobIdentifierRequired},
		{name: "empty nickname", args: []string{"--nickname", ""}, wantErr: errDataHistoryJobIdentifierRequired},
		{name: "both", args: []string{"--id", "job-id", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "ID and empty nickname", args: []string{"--id", "job-id", "--nickname", ""}, wantErr: errDataHistoryJobIdentifiersConflict},
		{name: "empty ID and nickname", args: []string{"--id", "", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			command := &cli.Command{Name: "selectjob", Flags: specificJobSubCommands, Action: func(c *cli.Context) error {
				id, nickname, err := dataHistoryJobIdentifier(c)
				if err != nil {
					return err
				}
				assert.Equal(t, tc.wantID, id, "job ID should match selected value")
				assert.Equal(t, tc.wantNickname, nickname, "nickname should match selected value")
				return nil
			}}
			app := &cli.App{Commands: []*cli.Command{command}}
			err := app.Run(append([]string{"gctcli", "selectjob"}, tc.args...))
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr, "invalid identifiers should return the expected error")
				return
			}
			require.NoError(t, err, "valid identifier must be accepted")
		})
	}
}

func TestSetDataHistoryJobStatus(t *testing.T) {
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
	for _, name := range []string{"deletejob", "pausejob", "unpausejob"} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				args    []string
				wantErr error
			}{
				{name: "empty ID", args: []string{"--id", ""}, wantErr: errDataHistoryJobIdentifierRequired},
				{name: "both", args: []string{"--id", "job-id", "--nickname", "job-name"}, wantErr: errDataHistoryJobIdentifiersConflict},
				{name: "ID and empty nickname", args: []string{"--id", "job-id", "--nickname", ""}, wantErr: errDataHistoryJobIdentifiersConflict},
				{name: "valid ID", args: []string{"--id", "job-id"}, wantErr: os.ErrNotExist},
			} {
				t.Run(tc.name, func(t *testing.T) {
					app := &cli.App{Commands: []*cli.Command{dataHistoryCommands}}
					err := app.Run(append([]string{"gctcli", "datahistory", name}, tc.args...))
					assert.ErrorIs(t, err, tc.wantErr, "status command should validate the selected identifier")
				})
			}
			t.Run("without flags", func(t *testing.T) { testHelpWithoutFlags(t, name) })
		})
	}
}
