package commands

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// checkinsFilingTransport has question 456 in Automatic Check-ins 555 in
// Source (123), and Dest (999) with Automatic Check-ins 900, which the filed
// question 4560 is in.
func checkinsFilingTransport() *familyTransport {
	return &familyTransport{gets: map[string]string{
		"/projects":           filingProjects,
		"/projects/123":       `{"id":123,"name":"Source","dock":[{"name":"questionnaire","id":555,"title":"Automatic Check-ins","enabled":true}]}`,
		"/projects/999":       `{"id":999,"name":"Dest","dock":[{"name":"questionnaire","id":900,"title":"Automatic Check-ins","enabled":true,"app_url":"https://3.basecamp.com/0099999/buckets/999/questionnaires/900"}]}`,
		"/questionnaires/555": `{"id":555,"title":"Automatic Check-ins","bucket":{"id":123,"name":"Source"}}`,
		"/questionnaires/900": `{"id":900,"title":"Automatic Check-ins","bucket":{"id":999,"name":"Dest"}}`,
		"/questions/456":      `{"id":456,"type":"Question","title":"What did you work on?","bucket":{"id":123,"name":"Source"},"parent":{"id":555,"title":"Automatic Check-ins","type":"Questionnaire"}}`,
		"/questions/4560":     `{"id":4560,"type":"Question","title":"What did you work on?","bucket":{"id":999,"name":"Dest"},"parent":{"id":900,"title":"Automatic Check-ins","type":"Questionnaire"}}`,
	}}
}

func TestCheckinsQuestionMoveToProject(t *testing.T) {
	transport := checkinsFilingTransport()
	run := runFamilyCommand(t, transport, NewCheckinsCmd(), "question", "move", "456", "--to-project", "Dest")
	require.NoError(t, run.err)

	assert.Equal(t, []string{"/99999/recordings/456/moves"}, transport.posts)
	assert.Equal(t, float64(900), transport.bodies[0]["filing_destination_id"])
	data := run.data(t)
	assert.Equal(t, float64(4560), data["id"])
	assert.Equal(t, float64(456), data["source_id"])
	assert.Equal(t, "Moved question #456 to Dest › Automatic Check-ins as question #4560", run.envelope.Summary)
	assert.Equal(t, "basecamp checkins question show 4560 --in 999", run.envelope.Breadcrumbs[0].Cmd)
}

func TestCheckinsQuestionMoveOntoItsOwnQuestionnaireIsRefused(t *testing.T) {
	transport := checkinsFilingTransport()
	run := runFamilyCommand(t, transport, NewCheckinsCmd(), "question", "move", "456", "--to-questionnaire", "555")
	e := run.failure(t)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Contains(t, e.Message, "is already in Automatic Check-ins 555")
	assert.Empty(t, transport.posts)
}

func TestCheckinsQuestionCopyWithoutDestinationGoesIntoItsOwnQuestionnaire(t *testing.T) {
	transport := checkinsFilingTransport()
	run := runFamilyCommand(t, transport, NewCheckinsCmd(), "question", "copy", "456")
	require.NoError(t, run.err)
	assert.Equal(t, []string{"/99999/recordings/456/copies"}, transport.posts)
	assert.Equal(t, float64(555), transport.bodies[0]["filing_destination_id"])
}

// answerFilingTransport adds answer 789 to question 456, and to Dest a
// question 901 that the filed answer 7890 is under.
func answerFilingTransport() *familyTransport {
	transport := checkinsFilingTransport()
	transport.gets["/question_answers/789"] = `{"id":789,"type":"Question::Answer","status":"active","title":"What did you work on?","bucket":{"id":123,"name":"Source"},"parent":{"id":456,"title":"What did you work on?","type":"Question"}}`
	transport.gets["/question_answers/7890"] = `{"id":7890,"type":"Question::Answer","title":"Any news?","bucket":{"id":999,"name":"Dest"},"parent":{"id":901,"title":"Any news?","type":"Question"}}`
	transport.gets["/questions/901"] = `{"id":901,"type":"Question","title":"Any news?","bucket":{"id":999,"name":"Dest"},"parent":{"id":900,"type":"Questionnaire"}}`
	transport.gets["/questionnaires/900/questions"] = `[{"id":901,"title":"Any news?"}]`
	return transport
}

func TestCheckinsAnswerMovesToTheQuestionNamed(t *testing.T) {
	for name, args := range map[string][]string{
		"by ID":                       {"--to-question", "901"},
		"by URL":                      {"--to-question", "https://3.basecamp.com/0099999/buckets/999/questions/901"},
		"by the project's only one":   {"--to-project", "Dest"},
		"by text":                     {"--to-project", "Dest", "--to-question", "any news?"},
		"by ID, in the project named": {"--to-project", "Dest", "--to-question", "901"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := answerFilingTransport()
			run := runFamilyCommand(t, transport, NewCheckinsCmd(), append([]string{"answer", "move", "789"}, args...)...)
			require.NoError(t, run.err)
			assert.Equal(t, []string{"/99999/recordings/789/moves"}, transport.posts)
			assert.Equal(t, float64(901), transport.bodies[0]["filing_destination_id"])
			assert.Equal(t, float64(7890), run.data(t)["id"])
			assert.Equal(t, "Moved check-in answer #789 to Dest › Any news? as check-in answer #7890", run.envelope.Summary)
			assert.Equal(t, "basecamp checkins answer show 7890 --in 999", run.envelope.Breadcrumbs[0].Cmd)
		})
	}
}

func TestCheckinsAnswerMoveRefusesAnUnclearQuestion(t *testing.T) {
	for name, tt := range map[string]struct {
		questions string
		args      []string
		code      string
		message   string
	}{
		"its own":             {"", []string{"--to-question", "456"}, output.CodeUsage, "is already in question 456"},
		"text alone":          {"", []string{"--to-question", "Any news?"}, output.CodeUsage, "needs a project"},
		"another project's":   {"", []string{"--to-project", "Dest", "--to-question", "456"}, output.CodeUsage, "not in --to-project 999"},
		"unknown text":        {`[{"id":901,"title":"Any news?"}]`, []string{"--to-project", "Dest", "--to-question", "Nope"}, output.CodeNotFound, `no check-in question "Nope"`},
		"several in project":  {`[{"id":901,"title":"A"},{"id":902,"title":"B"}]`, []string{"--to-project", "Dest"}, output.CodeAmbiguous, "2 questions"},
		"none in the project": {`[]`, []string{"--to-project", "Dest"}, output.CodeNotFound, "has no check-in question"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := answerFilingTransport()
			transport.gets["/questionnaires/900/questions"] = tt.questions
			e := runFamilyCommand(t, transport, NewCheckinsCmd(), append([]string{"answer", "move", "789"}, tt.args...)...).failure(t)
			assert.Equal(t, tt.code, e.Code)
			assert.Contains(t, e.Message, tt.message)
			assert.Empty(t, transport.posts)
		})
	}
}

func TestCheckinsAnswerCopyWithoutDestinationGoesUnderItsOwnQuestion(t *testing.T) {
	transport := answerFilingTransport()
	run := runFamilyCommand(t, transport, NewCheckinsCmd(), "answer", "copy", "789")
	require.NoError(t, run.err)
	assert.Equal(t, []string{"/99999/recordings/789/copies"}, transport.posts)
	assert.Equal(t, float64(456), transport.bodies[0]["filing_destination_id"])
}

// Every answer under a question has the question's title, so a copy is told
// apart by who wrote the original, and when.
func TestAnAnswersCopyIsLookedForByItsAuthorAndDate(t *testing.T) {
	transport := answerFilingTransport()
	transport.gets["/question_answers/789"] = `{"id":789,"type":"Question::Answer","status":"active","title":"What did you work on?","created_at":"2026-03-25T10:00:00.000Z","creator":{"id":7,"name":"Ann"},"bucket":{"id":123,"name":"Source"},"parent":{"id":456,"title":"What did you work on?","type":"Question"}}`
	transport.refuse = map[int64]int{789: 502}
	e := runFamilyCommand(t, transport, NewCheckinsCmd(), "answer", "copy", "789", "--to-question", "901").failure(t)
	assert.Equal(t, []string{"/99999/recordings/789/copies"}, transport.posts)
	assert.Contains(t, e.Hint, `basecamp recordings list Question::Answer --in 999 --status active --all`)
	assert.Contains(t, e.Hint, `then look for the answer created at 2026-03-25T10:00:00Z by "Ann" in Any news? (#901); a copy has its original's author and dates`)
}
