package session

// AskExample is a ready-made question about a ready-made input.
type AskExample struct {
	Title  string `json:"title"`
	State  string `json:"state,omitempty"`
	Schema string `json:"schema"`
}

// AskExamples are the Ask tab's Examples ▸, in the window and the web page.
var AskExamples = []AskExample{
	{"Support ticket: refund, topic, urgency", "Hi, I was charged twice for order #4417 (€48.50 each). Please refund the duplicate today — I need the money for rent.",
		`{"refund": {"type": "noul", "instructions": "Is the customer asking for a refund?"},
 "topic": {"type": "choice", "instructions": "What is the ticket about?", "criteria": {"billing": "payments, charges, refunds", "shipping": null, "account": null, "other": null}},
 "urgency": {"type": "score", "instructions": "How urgent is it?", "criteria": ["low", "medium", "high"]},
 "amount": {"type": "number", "instructions": "How much was charged each time?", "unit": "EUR"},
 "order": {"type": "text", "instructions": "The order number"}}`},
	{"Review: sentiment and stars", "The battery lasts two days and the screen is gorgeous, but the speaker crackles at full volume. Still, for the price I'd buy it again.",
		`{"positive": {"type": "noul", "instructions": "Is the review positive overall?"},
 "stars": {"type": "number", "instructions": "How many stars would the reviewer give?", "range": [1, 5], "step": 1},
 "flaws": {"type": "choice", "instructions": "What does the reviewer complain about?", "multiple": true, "criteria": {"battery": null, "screen": null, "sound": null, "price": null}}}`},
	{"Meeting note: date and owner", "Notes 3 March: Priya will send the revised budget to finance by Friday 7 March 2025; the launch moves to Q3.",
		`{"due": {"type": "date", "instructions": "When is the budget due?"},
 "owner": {"type": "text", "instructions": "Who sends the budget?"},
 "delayed": {"type": "noul", "instructions": "Was the launch delayed?"}}`},
	{"Picture: where are the things (add a picture)", "",
		`{"thing": {"type": "box", "instructions": "The main subject of the picture"},
 "people": {"type": "boxes", "instructions": "Each person", "max": 8}}`},
}
