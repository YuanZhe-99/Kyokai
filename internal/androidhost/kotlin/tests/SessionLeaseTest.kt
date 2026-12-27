// Standalone JVM test. Compile with the package line and SessionLease class from Androidhost.kt.
package com.github.yuanzhe_99.kyokai.internal.androidhost

/** Exercises Android callbacks with a deterministic clock and injectable platform failures. */
private class Fixture {
    var now = 0L
    var starts = 0
    var accepted = true
    var cancelFails = false
    var releaseFails = false
    var stopFails = false
    var promoteFails = false
    val promotions = mutableListOf<Pair<Any, String>>()
    val labels = mutableListOf<String>()
    val durations = mutableListOf<Long>()
    val stopped = mutableListOf<Any>()
    val released = mutableListOf<Any>()
    val lease = SessionLease<Any>(
        now = { now },
        start = { starts++; accepted },
        cancel = { check(!cancelFails) },
        promote = { owner, text, label, duration ->
            check(!promoteFails)
            labels.add(label)
            promotions.add(owner to text)
            durations.add(duration)
        },
        release = { check(!releaseFails); released.add(it) },
        stop = { check(!stopFails); stopped.add(it) },
    )
}

/** Checks acknowledgments and externally observable effects across interleaved generations. */
fun main() {
    with(Fixture()) {
        val owner = Any()
        check(!lease.update("first", 1))
        now = 500
        check(!lease.update("latest", 2, "new"))
        check(!lease.update("first", 1, "old"))
        check(!lease.update("", 1) && starts == 1)
        now = 1_500
        lease.started(owner)
        check(promotions.single() == (owner to "latest") && durations.single() == 59_000L)
        check(labels.single() == "new")
        check(!lease.update("", 2))
        check(lease.update("latest", 3) && promotions.size == 2 && durations.last() == 60_000L)
        releaseFails = true
        check(!lease.update("", 4))
        lease.destroyed(owner)
        releaseFails = false
        check(lease.update("", 5) && owner in released)
        check(!lease.update("old", 3) && starts == 1)
    }
    with(Fixture()) {
        val owner = Any()
        check(!lease.update("a", 1))
        lease.started(owner)
        promoteFails = true
        check(!lease.update("b", 2) && owner in released && owner in stopped)
        check(!lease.update("", 1) && !lease.update("b", 3) && starts == 2)
    }
    with(Fixture()) {
        accepted = false
        check(!lease.update("a", 1))
        accepted = true
        check(!lease.update("a", 2) && starts == 2)
        now = 3_500
        check(!lease.update("b", 3) && starts == 2)
        now = 7_500
        check(!lease.update("c", 4) && starts == 3)
        cancelFails = true
        check(!lease.update("", 5))
        cancelFails = false
        check(lease.update("", 6))
        val late = Any()
        lease.started(late)
        check(promotions.isEmpty() && late in stopped)
    }
    with(Fixture()) {
        val old = Any()
        val current = Any()
        check(!lease.update("a", 1))
        lease.started(old)
        stopFails = true
        check(!lease.update("", 2))
        stopFails = false
        check(lease.update("", 3) && old in stopped)
        check(!lease.update("b", 4))
        lease.started(current)
        lease.destroyed(old)
        lease.timeout(old)
        check(lease.update("b", 5) && current !in stopped)
        lease.timeout(current)
        check(current in stopped && !lease.update("b", 6))
        lease.forceStop()
        lease.started(Any())
        check(!lease.update("c", 7) && starts == 3 && promotions.size == 3)
    }
    with(Fixture()) {
        val owner = Any()
        check(!lease.update("a", 1))
        promoteFails = true
        lease.started(owner)
        check(owner in stopped && !lease.update("a", 2) && starts == 2)
        now = 60_000
        promoteFails = false
        lease.started(Any())
        check(promotions.isEmpty())
    }
}
