use super::tests::{device, session};
use super::*;
use std::pin::Pin;
use std::task::{Context, Poll, Waker};

/// A real TCP connection whose writes leave a little later, on a task of
/// their own, and whose unsent bytes are lost when it is dropped; a
/// flush waits until they left.
struct Lossy {
    rd: tokio::net::tcp::OwnedReadHalf,
    tx: mpsc::UnboundedSender<Vec<u8>>,
    pending: Arc<AtomicUsize>,
    waker: Arc<Mutex<Option<Waker>>>,
    sending: tokio::task::JoinHandle<()>,
}

impl Lossy {
    fn new(stream: tokio::net::TcpStream) -> Lossy {
        let (rd, mut wr) = stream.into_split();
        let (tx, mut rx) = mpsc::unbounded_channel::<Vec<u8>>();
        let pending = Arc::new(AtomicUsize::new(0));
        let waker: Arc<Mutex<Option<Waker>>> = Arc::default();
        let (left, wake) = (pending.clone(), waker.clone());
        let sending = tokio::spawn(async move {
            while let Some(bytes) = rx.recv().await {
                tokio::time::sleep(Duration::from_millis(20)).await;
                if wr.write_all(&bytes).await.is_err() {
                    return;
                }
                if left.fetch_sub(bytes.len(), Ordering::SeqCst) == bytes.len()
                    && let Some(w) = wake.lock().unwrap().take()
                {
                    w.wake();
                }
            }
        });
        Lossy {
            rd,
            tx,
            pending,
            waker,
            sending,
        }
    }
}

impl Drop for Lossy {
    fn drop(&mut self) {
        // What has not left is lost with the socket.
        self.sending.abort();
    }
}

impl AsyncRead for Lossy {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut tokio::io::ReadBuf<'_>,
    ) -> Poll<std::io::Result<()>> {
        Pin::new(&mut self.rd).poll_read(cx, buf)
    }
}

impl AsyncWrite for Lossy {
    fn poll_write(
        self: Pin<&mut Self>,
        _: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<std::io::Result<usize>> {
        self.pending.fetch_add(buf.len(), Ordering::SeqCst);
        let _ = self.tx.send(buf.to_vec());
        Poll::Ready(Ok(buf.len()))
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        if self.pending.load(Ordering::SeqCst) == 0 {
            return Poll::Ready(Ok(()));
        }
        *self.waker.lock().unwrap() = Some(cx.waker().clone());
        if self.pending.load(Ordering::SeqCst) == 0 {
            Poll::Ready(Ok(()))
        } else {
            Poll::Pending
        }
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        self.poll_flush(cx)
    }
}

/// Regression: the host dropped the connection right after writing its
/// refusal, and over EasyTier the refusal never left: the controller's
/// tunnel ended `broken` instead of naming why it was refused.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_refusal_reaches_the_controller_before_the_connection_closes() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access.set_serve(Serve::None);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let at = listener.local_addr().unwrap();
    let h = host.clone();
    tokio::spawn(async move {
        let (stream, from) = listener.accept().await.unwrap();
        let from = Source {
            network: 0,
            ip: from.ip(),
        };
        serve(h, Lossy::new(stream), from).await;
    });
    let stream = tokio::net::TcpStream::connect(at).await.unwrap();
    let dialed = host.identity.device_id();
    let kind = Kind::Tunnel(crate::tunnel::Service::Ssh);
    let (id, stop) = begin_as(&controller, &dialed, Remember::default(), kind);
    let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
    let want = vec![Permission::UseSsh];
    let done = connect(
        controller.clone(),
        id,
        stop,
        stream,
        dialed,
        password,
        want,
        None,
    );
    let outcome = tokio::time::timeout(Duration::from_secs(10), done)
        .await
        .expect("the controller hears back");
    assert!(matches!(outcome, Outcome::Done));
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "absent"})
    );
}
