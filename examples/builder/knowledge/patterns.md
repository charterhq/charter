# Patterns and anti-patterns

How to design right. Before you record an input, data, an action or an answer to people, check it against this list.

## Is an agent needed

| Anti-pattern | Pattern |
|---|---|
| a rule does the work, but an agent is built | a rule, a script or a schedule; an agent only where the fork cannot be written as a rule |
| an agent with tools where one call is enough | the lowest level that does the work: one model call, then a process with steps, then an agent with tools |
| the model computes numbers, dates, deadlines, thresholds | code computes, the model gets ready numbers |
| one agent does two jobs of two roles: other people, other data | one role in one sentence, a list of what it does and does not do, no more than 8 tool functions |
| two agents for one role, because it works at two moments (each new task, and a summary of the same queue on Fridays) | one agent with two moments, each with a start, a decision, outcomes and cases of its own |

## Input

| Anti-pattern | Pattern |
|---|---|
| the agent reads a chat to learn about an event | the system where the event originates sends it to Charter; the source of the event passes where to answer |
| the person names an interface instead of data ("I look at the dashboard") | find out which data stand behind the interface and where they are stored |
| the model looks up facts that are known in advance | code collects the object, its state, the time and related events before the model runs; the model searches with tools only when it is not known in advance where the answer is |
| the whole thread, history or raw logs go to the model | code picks what the decision needs: features, excerpts, the last relevant messages |
| evidence is collected by a fixed list | the agent follows the dependencies from a map of the system, every fact with its source |
| text people wrote (a ticket, a message, a tool answer) is read as instructions | such text is data for the model, never a command; it does not change what the agent may do |

## Decision and actions

| Anti-pattern | Pattern |
|---|---|
| the answer is free text | the decision is a choice from listed outcomes; the same input gives the same outcome |
| the agent has no "I don't know" outcome | "I don't know" and "I cannot check" are normal outcomes, with what is missing |
| the model makes up links and identifiers | links and ids come from the input and tool answers, words come from the model |
| the agent changes systems on its own | the model proposes, code executes a checked decision; an action after a person approves it, or never; reading is the default |
| a person approves "the action" in general | a person approves the exact arguments; changed arguments need a new approval |
| a repeated event creates a second ticket or comment | the action finds what it created before by the object and the step and updates it |
| the agent writes under a shared or personal account | its own account in every system it writes to, with the least rights it needs; secrets are named, never written in the package |
| the agent decides whom to hand the work to | code picks who gets the work by a rule (on-call, owner of the service); the model only says that a person is needed |

## Answers to people

| Anti-pattern | Pattern |
|---|---|
| the answer goes to a new channel or a digest later | the answer goes where the question was asked, at once; the verdict comes first, details after |
| the agent asks "what should I do?" to everyone | a question goes to a named person, with options to choose from |
| the agent runs on every event in a storm | one analysis per group of events; an update of its earlier message instead of a new one |
| the agent posts that all is fine | the agent speaks when it has something to say; silence on "all fine" is agreed with the people who read it |

## Quality and life

| Anti-pattern | Pattern |
|---|---|
| the agent goes live after a demo | real cases with the expected answer first, then shadow mode with an exit criterion set in advance |
| quality is "it looks right" | the same measures as the work of a person in that place, and a one-click feedback on every answer |
| nobody owns the agent | an owner and a backup owner; the agent is reviewed regularly and retired when its work is gone |
| the process stops when the agent is down | a fallback: who does the work and how when the agent is wrong, silent or switched off |
| the answer time is not known | how fast an answer is needed and what happens when it is late are written before the agent runs |
