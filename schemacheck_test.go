package mcp_test

import (
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

type BookingInput struct {
	City   string   `json:"city" min:"2" pattern:"^[A-Za-z ]+$"`
	Nights int      `json:"nights" min:"1" max:"14"`
	Room   string   `json:"room,omitzero" enum:"single,double"`
	Guests []string `json:"guests,omitzero" max:"2"`
	Extras struct {
		Breakfast bool `json:"breakfast"`
	} `json:"extras,omitzero"`
}

type BookTool struct{}

func (BookTool) Description() string { return "Books a room." }
func (BookTool) Schema() mcp.Schema  { return mcp.SchemaOf[BookingInput]() }
func (BookTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Booked " + r.String("city") + "."), nil
}

type StrictTool struct{}

func (StrictTool) Description() string { return "Takes only a code." }
func (StrictTool) Schema() mcp.Schema {
	return mcp.Schema{
		"type":                 "object",
		"properties":           map[string]any{"code": map[string]any{"type": []string{"string", "integer"}}},
		"additionalProperties": false,
	}
}
func (StrictTool) Handle(*mcp.Request) (*mcp.Response, error) { return mcp.Text("ok"), nil }

func TestArgumentsAreCheckedAgainstTheSchemaWhenAsked(t *testing.T) {
	server := &mcp.Server{Name: "Hotel", ValidateInput: true, Tools: []mcp.Tool{BookTool{}, StrictTool{}}}
	client := testServer(t, server)

	client.Tool(BookTool{}, map[string]any{"city": "Paris", "nights": 2, "room": "double"}).AssertOK().AssertSee("Booked Paris.")
	client.Tool(BookTool{}, map[string]any{}).AssertHasErrors("The city argument is required.", "The nights argument is required.")
	client.Tool(BookTool{}, map[string]any{
		"city":   "P4",
		"nights": 2.5,
		"room":   "suite",
		"guests": []any{"a", "b", "c"},
		"extras": map[string]any{"breakfast": "yes"},
	}).AssertHasErrors(
		"The city argument format is invalid.",
		"The nights argument must be an integer.",
		"The room argument must be one of [single double].",
		"The guests argument must not have more than 2 items.",
		"The extras.breakfast argument must be true or false.",
		"The extras.breakfast argument",
	)
	client.Tool(BookTool{}, map[string]any{"city": "X", "nights": 15}).
		AssertHasErrors("The city argument must be at least 2 characters.", "The nights argument must not be greater than 14.")

	client.Tool(StrictTool{}, map[string]any{"code": 7}).AssertOK()
	client.Tool(StrictTool{}, map[string]any{"code": true}).AssertHasErrors("The code argument must be a string or an integer.")
	client.Tool(StrictTool{}, map[string]any{"other": 1}).AssertHasErrors("The other argument isn't allowed.")
}

func TestArgumentsReachToolsUncheckedByDefault(t *testing.T) {
	testServer(t, &mcp.Server{Name: "Hotel", Tools: []mcp.Tool{BookTool{}}}).
		Tool(BookTool{}, map[string]any{"city": "P4"}).AssertOK()
}
