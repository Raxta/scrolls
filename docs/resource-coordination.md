# Share a host between heavy jobs

[Русский](./resource-coordination.ru.md) · [Record a verification result](./ticket-commits.md)

This is a design proposal for contributors. We recommend a separate change to Harness. One dispatcher per host runs **one heavy command at a time** across all projects. It reserves the slot immediately before launch. Preparation, light commands and result processing need no slot. Other hosts have their own slots.

## Who controls launch

| Option | Who checks permission and what it covers |
| --- | --- |
| Harness | The dispatcher classifies the command and starts the process itself. It can observe completion. All workers on the host must use the same dispatcher. Direct launches bypass this rule. |
| Scrolls via MCP | The server could grant reservations to multiple coordinators. This would require new operations and shared host identifiers. The worker would still have to check permission before launch and confirm termination. |
| Execution environment | To enforce the limit, route launches through a queue with one worker and prevent direct launches. Set CPU and memory limits separately in the runtime. |

Today, [mutexes](../internal/lockmgr/lockmgr.go) protect [ticket writes](../internal/app/tickets.go) within the Scrolls process. For Agent, the [dependency check](../internal/domain/fsm.go) applies when a ticket moves from `ready` to `in_progress`. [Recording a result](../internal/app/ticket_verification.go) does not run tests. The proposal keeps the MCP contract, ticket states and transition rules unchanged.

## How the dispatcher holds the slot

1. The dispatcher handles requests in sequence. Before launch, it checks availability and records the grant in a durable local log as one atomic operation. The owner is the pair `(ticket UID, run_id)`. Each grant has a unique number. The dispatcher checks both the owner and the number on each change. After a lost reply, the dispatcher uses the request ID in the log to return the existing grant's status without starting another process.
2. If the slot is busy, the dispatcher returns `busy` with a retry delay. The worker waits without locking the ticket and retries until cancellation or a deadline. Cancelling a wait stops retries. If the dispatcher has already granted the slot, cancellation applies to that grant number.
3. The owner renews the grant regularly before it expires on the dispatcher's monotonic clock. An expired grant cannot be renewed. On cancellation, the dispatcher requests termination of the entire process group. If the owner disconnects and the grant expires, the dispatcher continues to monitor the group. Even an explicit release request leaves the slot occupied until the runtime confirms that the entire group has exited.
4. On restart, the dispatcher first restores outstanding grants from the log. It checks each group by a stable launch identifier. A PID alone is insufficient. If the state is unknown, for example after a crash between the log entry and launch, the slot stays occupied until an operator confirms that no processes remain. A log failure prevents new heavy launches.
5. The dispatcher records the time, host, owner, grant number, event and reason for each decision, including denial, renewal, cancellation, expiry, recovery and release. It omits commands and secrets. It must record the release before it can grant the slot again.

## How to test an implementation

1. On one host, start heavy test A from project `alpha`. Hold it at a barrier. Request heavy build B and light check C from project `beta`. B receives `busy` and C finishes while A is still running.
2. Open the barrier. Once all processes for A exit, a retry from B must get a new grant. Late renewal, cancellation and release requests from A must leave B running.
3. Repeat with simultaneous requests from A and B. Exactly one must succeed. Test a retry after a lost reply, cancellation while waiting and a renewal that races with expiry.
4. Disconnect the owner of A and let the grant expire. Restart the dispatcher while a child process of A is running. B must wait for confirmed exit. Also test a crash before launch, log failure and recovery with an unknown process state. Check the log for overlapping heavy jobs.
