# Architecture Document

## Pre-requisites

- Need to start off which some strong static analysis which can enforce my own
  rules (mostly tiger style tbh) and can then be added to in order to facilitate
  automated review of code.

## Components / Namespaces

- provider - there will always be provider specific code, I want to cover:
    - local LLMs via llama.cpp (using /v1/messaging openai api spec)
    - openai luna/sol models (think ironically this uses a new api)
    - hyper (crush) inference provider
    - google for gemini neon etc

- tui - 2 parts, 1 for rendering (either DIY or using bubbletea/go or
  ratatui/rust etc), 1 for input handling

- server - for two reasons:
    - 1. JSON server interface for LLM feedback during development of the actual
         harness
    - 2. gives us the ability to run background/scheduled tasks in hex OR even
         further down the line work with a remote installation of hex too (not
         considering any time soon).

- verification - we need to make this a first party thing
    - lsps
    - linters, supporting custom rules, likely need to implement per language
    - maybe custom code for things like max additions per reviewable block
    - this should run as part of hex to provide feedback during a chat session,
      when LLM turn ends validation runs before handing back to the user. It
      needs to be FAST.

- llm - lots of LLM specific impl needed unsurprisingly:
    - system prompts (both for orchestrating llms and subagents)
    - tool call setup and definitions
    - subagent interaction, most likely done with tools only orchestrator
      (delegate_subagent) and subagent (report/result)

- chat - the chat UI or more specifically how chat is composed vs. how it is
  rendered (taken care of by tui module) will be important
  - how do you display tool calls? thinking blocks? distinguish between user/llm
    response etc.

- sandbox - (or maybe security is a better name for this) either way we need to
  be able to isolate the LLM from the rest of the system in some respects
  - whether this is deciding what a dangerous prompt is and blocking it
  - or containerising/sandboxing the environment somehow to prevent tool calls
    doing bad stuff!

- cli - for starting the server, for running a prompt in the background or
  scheduling/checking list of tasks.

## Language

- Go is a strong contender, we've already go LSPs planned to integrate with
  their own implementations and it's easily fast enough so going for hard-core
  tiger style may be too much.

- Zig is THE language to write an application using tiger style, I think it
  could be amazing but will be harder to get going.

- Rust, not my favourite language but it's probably going to get benefits from
  both zig/go's columns of pros/cons.

## Implementation Detail

- JSON/server API, in addition to a TUI we want something an agent can query and
  inspect the state of easily to give strong feedback for changes made and
  debugging problems. And also be able to control the application by issuing
  commands directly i.e 'close modal' command instead of having to
  click/keypress in a terminal.

- Storage
    - 2 JSON/YAML files, 1 for config, 1 for storing state about the application i.e
      api keys/auth or project specific overrides (useful when you are the only
      user of hex and it doesn't make sense to include in project repo).
    - [undecided] SQLite for storing sessions and everything else basically
      except for config, if we go with this then we probably don't need a
      JSON/YAML for storing state, just for config. Trade off here is that it
      adds complexity and forcing me not to be able to refer back to sessions
      could be a real positive when I can't rely on it.

- 
