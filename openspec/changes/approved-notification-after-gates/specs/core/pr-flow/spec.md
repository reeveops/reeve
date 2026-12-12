# PR flow - deltas

## ADDED Requirements

### Requirement: Multi-stack applies decide every gate before the first apply

An apply with more than one target stack MUST evaluate the gates of every target stack before the first engine call.
Every gate decision MUST use the state before this run applied anything.
An earlier stack's apply MUST NOT re-run a later stack's gates.

Reeve MUST take the lock of every passing stack in the gate phase and keep its lease alive until that stack's apply ends.
Another PR MUST NOT take a passing stack's lock while earlier stacks in the run apply.

#### Scenario: The first apply changes the second stack's gate inputs

- **GIVEN** an apply of stacks A and B whose gates both pass
- **WHEN** A's apply dismisses the PR's approvals and another PR asks for B's lock
- **THEN** B's lock is already held by this PR when A applies
- **AND** the other PR queues behind B
- **AND** B applies on the gate decision made before A applied
