package provider

// CapWire says whether a request wire requires an output cap on every request.
//
// Unstable: terva's own convention carries no promise before 1.0.
type CapWire int

// The CapWire values.
//
// Unstable: terva's own convention carries no promise before 1.0.
const (
	// CapOptional is a wire where the server picks a cap when the request
	// names none: OpenAI chat completions and the Responses API.
	CapOptional CapWire = iota
	// CapRequired is a wire that refuses a request without one: the Anthropic
	// Messages API.
	CapRequired
	// CapBedrock is Bedrock Converse. It requires a cap too, but a Bedrock
	// model the catalog does not know is usually not Claude: discovery lists
	// Llama, Mistral, Titan and Cohere models with no limit, and many of them
	// refuse anything above 4096 or 8192.
	CapBedrock
)

// requiredWireMaxOutput is the cap a required-field wire sends for a model
// terva cannot identify. See anthropicCompatMaxOutput for why it is 16384 and
// not 32768.
const requiredWireMaxOutput = anthropicCompatMaxOutput

// bedrockUnknownMaxOutput is Bedrock's cap for a model the catalog does not
// know. It stays at the 4096 Bedrock always sent, because a higher one makes
// a model with a lower limit refuse every turn, and nothing retries a refused
// cap yet. Step 3 of docs/plans/output-token-caps.md adds that retry, and the
// value can rise to requiredWireMaxOutput once it lands.
const bedrockUnknownMaxOutput = 4096

// UnknownModelMaxOutput is the output cap for a model terva cannot identify: a
// gateway's private alias, a local model, or a model newer than this build.
// Every path that has to invent a cap for such a model asks here, so no path
// keeps its own number.
//
// A required-field wire gets a real cap. An optional one gets 0, which every
// request builder reads as "send no field", so the server applies its own
// default. That default is the right one for a local server: terva does not
// know the model, and the server does.
//
// 🚨 A hardcoded 8192 on the compatible-slot placeholders cut long replies from
// local models short, silently, until discovery overwrote it. A session that
// started first kept 8192 for its whole life.
//
// configured is the user's setting, which the caller reads from its own
// configuration, because this package reads no configuration. No setting
// exists yet, so every caller passes 0 and this function ignores the value.
// Step 4 of docs/plans/output-token-caps.md gives it a meaning.
//
// Unstable: terva's own convention carries no promise before 1.0.
func UnknownModelMaxOutput(wire CapWire, configured int) int {
	_ = configured
	switch wire {
	case CapRequired:
		return requiredWireMaxOutput
	case CapBedrock:
		return bedrockUnknownMaxOutput
	}
	return 0
}

// CompatSlotCapWire is the wire of a compatible slot: the Anthropic-compatible
// slot requires the field, and the OpenAI-compatible slot does not.
//
// Unstable: terva's own convention carries no promise before 1.0.
func CompatSlotCapWire(providerID string) CapWire {
	if providerID == AnthropicCompatProvider {
		return CapRequired
	}
	return CapOptional
}
