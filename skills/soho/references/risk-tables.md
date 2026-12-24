# Risk tables: cases to test, by kind of slice

Use this page when you write a brief, write its tests or review the change. Find the tables that match what the slice touches; one slice can match several. Each row names a case and the test that proves it. A row that does not apply needs no test.

A brief copies the rows that apply and adds the values of the project, such as roles, limits and allowed fields. The worker writes one test per row. The reviewer checks that each test fails when the rule is removed.

## Every slice

| Case | Test that proves it |
|---|---|
| A test that creates a resource | The cleanup also runs when the test fails halfway, and removes only what this test created. A cleanup failure does not replace the original error |

## Protected routes and denials

| Case | Test that proves it |
|---|---|
| The caller has no token | One request without a token, for each new or changed route, is refused |
| The caller has a role that is not enough, such as a read-only key | One request with that role, for each route, is refused and changes nothing |
| The caller has the right role | One request with that role, for each route, succeeds |
| The caller cannot read the resource, and a business rule would refuse the action too | The answer is the same as for a resource that does not exist. A mutant that checks the business rule first makes the test fail |

## Parsers and input validators

| Case | Test that proves it |
|---|---|
| Encoded input | The input is decoded exactly once, before any check. An encoded valid value passes, an encoded value over the limit is refused, and a value encoded twice is not decoded twice |
| Invalid input in a property test | The generator also produces invalid input. For a UUID field: the URN form, the form without hyphens, and a number in place of the text |
| A nested path | One, two, and three or more levels, with a mutant for each level |
| A matcher or classifier that becomes looser | The brief lists what the baseline refused. Each entry of that list has a negative case |

## List and query parameters

| Case | Test that proves it |
|---|---|
| An encoded key or an encoded value | Both give the same result as the plain form, limits included |
| A key that appears twice | The result is the one the brief states |
| A number with a sign, such as `+10` | The result is the one the brief states |
| A comma inside a value of a list | The value stays whole |
| An empty value, and an empty value that is repeated | Each gives the result the brief states |
| One value, and several values | Both forms give the right list |

## Messages built from data

| Case | Test that proves it |
|---|---|
| Fields that a message may show | The brief lists the allowed fields. A field outside the list does not appear in the message, also when it is reached through a relation or a nested path of one, two, or three or more levels |
| Free text | A free-text field is never in the list of allowed fields. If it must appear, a mask by pattern runs on the final text |
| A personal number typed in free text | The test puts the number in the middle of a sentence, with and without punctuation, in every field that a user can type. The number does not appear in the message |
| Unusual values | Null, an unknown operator, an object without a display form, a list of one item, and a range each give a readable message |
| Grouping and keys | Two equal values that are different objects fall in the same group: the comparison is by value, not by reference |
| Rules of the message | Each rule in the brief has its own test |

## Locks and guards under concurrency

| Case | Test that proves it |
|---|---|
| A lock protects a section | The barrier of the test is inside the critical section, and the test asserts that the lock is held there. A mutant that releases the lock early makes it fail |
| A conditional update guards a change of state | Two concurrent callers hold the same stale read. Exactly one of them wins, and the effect happens once |
| Cleanup removes an entry from a registry | A successor registers under the same key before the old run cleans up. The cleanup removes only the entry it owns, and the successor stays |
| A wait inside another wait | The resource stays busy the whole time. The total wait stays within the outer bound, because every inner wait counts against it |

## Processes

| Case | Test that proves it |
|---|---|
| Stop during the start | TERM arrives while a build or another start step runs. The stop acts at once, not after that step |
| Stop of the whole tree | The process has a child and a grandchild. After the stop, none of them is alive |
| A child that ignores TERM | KILL follows within the stated bound. The same holds when a start timeout causes the stop |
| Readiness | The ready signal comes only after the port is bound, and a request sent right after it succeeds |
| Exit after ready | The process ends after its ready signal. The caller notices and does what the brief states |
| A long-running service that starts tasks | After many cycles, the test counts the finished tasks that were collected. The set of tasks does not grow |

## State on disk and swaps of a file

| Case | Test that proves it |
|---|---|
| Swap of a file or directory | A simulated crash between every two steps. The next start handles the leftovers as the brief states |
| Partial state | The brief states the answer for each combination, such as a database without its key. Each combination has a test |
| A fix that is one new call, such as a checkpoint | One test fails when that call is removed |

## API documents next to the code

This table covers an OpenAPI document or a JSON schema. The brief lists what must agree: required fields, limits, null in optional fields, integer ranges, and the errors that the transport answers by itself.

| Case | Test that proves it |
|---|---|
| Responses | A real response of the running code passes the schema, with an optional field set to null too |
| Requests | A request that breaks each rule of the document is refused by the running code |
| Errors of the transport | A malformed body (400), a method that is not allowed (405) and headers that are too large (431) answer as the document says |

## User-facing errors

| Case | Test that proves it |
|---|---|
| Language | The error follows the language of the product, also when it comes from a library |
| A fix that catches an exception | The catch is narrow, or it logs the error and a test checks the log. An unrelated exception is not hidden |
