# Patterns and anti-patterns

How to design right. Before you record an input, data or an action, check it against this list.

| Anti-pattern | Pattern |
|---|---|
| the agent reads a chat to learn about an event | the system where the event originates sends it to Charter; the source of the event passes where to answer |
| the person names an interface instead of data ("I look at the dashboard") | find out which data stand behind the interface and where they are stored |
| evidence is collected by a fixed list | the agent follows the dependencies from a map of the system, every fact with its source |
| the model computes numbers, dates, deadlines, thresholds | code computes, the model gets ready numbers |
| the model makes up links and identifiers | links and ids come from the input and tool answers, words come from the model |
| the agent runs on every event in a storm | one analysis per group of events |
| the agent changes systems on its own | an action after a person approves it, or never; reading is the default |
| the agent has no "I don't know" outcome | "I don't know" and "I cannot check" are normal outcomes |
| a rule does the work, but an agent is built | a rule, a script or a schedule; an agent only where the fork cannot be written as a rule |
