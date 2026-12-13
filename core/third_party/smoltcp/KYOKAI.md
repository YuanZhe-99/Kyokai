# smoltcp 0.14.0, as Kyokai builds it

This directory is the smoltcp 0.14.0 crate as published on crates.io
(`smoltcp-0.14.0.crate`, upstream commit
`cbfe05f835cfc75bf781addc1c0eb2e1a0df1ea3`, https://github.com/smoltcp-rs/smoltcp),
licensed 0BSD (`LICENSE-0BSD.txt`), with the changes below. `core/Cargo.toml`
puts it in place of the crates.io release with `[patch.crates-io]`; EasyTier's
in-process TCP/IP stack is the only user. Every changed place in
`src/socket/tcp.rs` and `src/socket/tcp/congestion/cubic.rs` is marked
`Kyokai:`.

1. `RTTE_MIN_RTO`, the floor of the retransmission timeout, is 200 ms (Linux's
   `TCP_RTO_MIN`) instead of 1 second, so a lost segment on a fast path is sent
   again after a fifth of a second rather than a whole one.
2. Selective-acknowledgement loss recovery (`Recovery`, after RFC 6675). Upstream
   sends only the first lost segment of a window again (fast retransmit); a
   second loss in the same window then waits out the retransmission timeout and
   goes again with everything sent after it, from a one-segment window. Now the
   sender keeps the ranges the receiver reports holding and enters recovery on
   three duplicate acknowledgements, on three acknowledgements that report new
   bytes above a hole (RFC 6675's DupAcks, those carrying data or window
   updates included: upstream never counts them, so a sender of small
   messages beside a stream coming back, as input beside video, had only its
   retransmission timeout), or once three segments' worth arrived above a
   hole. In recovery it sends each hole again, one segment per
   acknowledgement, until what was outstanding when it began is acknowledged.
   A retransmission timeout still starts over as before.
3. A receiver reports up to three ranges it holds in each acknowledgement
   (RFC 2018), not one, so a sender learns every hole at once.
4. CUBIC grows by the bytes each acknowledgement covers (byte counting,
   RFC 3465), in slow start up to `ssthresh`, not by one segment an
   acknowledgement: a receiver that takes a burst in one poll acknowledges it
   once, and counting acknowledgements grew the window at about half speed.
   The two upstream tests that assumed one segment an acknowledgement
   (`slow_start_works`, `progress_to_ca_via_rto`) say so now.
5. CUBIC tells random loss from congestion (TCP Veno's test, IEEE JSAC 2003):
   the round-trip estimator keeps the least round trip measured, and a loss
   with under three segments queued in the path (cwnd × (srtt − least) / srtt)
   cuts the window by a tenth (`BETA_RANDOM`, from cwnd) instead of 30 % (from
   the data in flight), without fast convergence, and the window grows back at
   Reno's pace (α = 1). A retransmission timeout still counts as congestion,
   as does every loss before a round trip is measured. Test
   `random_loss_cuts_less`.
6. Tail Loss Probe (RFC 8985): when data is in flight on an established socket
   with a measured SRTT and no active loss recovery, a probe timer fires at
   `max(2 × srtt, 25 ms)` (plus 10 ms delayed-ACK margin for a single segment)
   when that is shorter than RTO, retransmitting the highest unacknowledged
   segment once without collapsing `cwnd` or backing off `rto`. A lost tail
   segment (end of a video frame or isolated input event with no following
   segments to trigger duplicate ACKs) then recovers in ~2–3 RTTs instead of
   waiting out the 200 ms+ retransmission timeout. Test
   `tail_loss_probe_recovers_before_rto`.

On a smoltcp update, unpack the new release's `.crate` here, make the same
changes, and run `cargo test --manifest-path core/Cargo.toml --workspace`
(`kyokai-core/tests/smoltcp.rs` checks them) and the crate's own tests,
`CARGO_TARGET_DIR=core/target/vendored-smoltcp cargo test --manifest-path
core/third_party/smoltcp/Cargo.toml --lib --features socket-tcp-cubic`.
`go run ./tools/deps check` reports when a newer smoltcp is out.
