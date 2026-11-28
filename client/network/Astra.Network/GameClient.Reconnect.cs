using Google.Protobuf;

namespace Astra.Network;

public sealed partial class GameClient
{
    private readonly Func<CancellationToken, Task>? _prepareReconnect;
    private ReconnectSchedule? _reconnect;
    private Task<Exception?>? _reconnectPreparation;
    private CancellationTokenSource? _reconnectPreparationCancellation;

    /// <summary>True during automatic backoff, preparation, connection and room admission.</summary>
    public bool IsReconnecting => _reconnect is not null;

    /// <summary>Started attempts in the latest automatic recovery, including after it ends. An explicit connection operation resets the count.</summary>
    public int ReconnectAttempts { get; private set; }

    private void ConnectionLost(string error, double now, bool retryable)
    {
        if (retryable && (IsReconnecting || State == ClientState.Active && CanResume && _options.Reconnect is not null))
        {
            if (_reconnect is null)
            {
                _reconnect = new ReconnectSchedule(_options.Reconnect!, now);
                ReconnectAttempts = 0;
            }
            Error = error;
            CloseTransport();
            if (_reconnect.Schedule(now))
                State = ClientState.Reconnecting;
            else
                Fail($"Automatic reconnect exhausted its retry budget. {error}");
        }
        else if (IsReconnecting)
        {
            Fail(error);
        }
        else
        {
            Error = error;
            CloseTransport();
            if (!CanResume)
                AbandonPredictions();
        }
    }

    private bool UpdateReconnect(ReconnectSchedule recovery, double now)
    {
        if (recovery.Expired(now))
        {
            Fail("Automatic reconnect exceeded its time budget.");
            return true;
        }
        if (State is ClientState.Connecting or ClientState.Joining)
        {
            if (now < _joinDeadline)
                return false;
            ConnectionLost("Reconnect attempt timed out.", now, retryable: true);
            return true;
        }

        if (_reconnectPreparation is { } preparation)
        {
            if (now >= recovery.AttemptDeadline)
                Fail("Reconnect preparation timed out.");
            else if (preparation.IsCompleted)
            {
                _reconnectPreparation = null;
                _reconnectPreparationCancellation?.Dispose();
                _reconnectPreparationCancellation = null;
                var error = preparation.GetAwaiter().GetResult();
                if (error is null)
                    DialReconnect(recovery);
                else
                    Fail($"Reconnect preparation failed: {error.Message}");
            }
            return true;
        }

        if (recovery.TryBegin(now))
        {
            ReconnectAttempts = recovery.Attempts;
            if (_prepareReconnect is null)
                DialReconnect(recovery);
            else
            {
                var cancellation = new CancellationTokenSource();
                _reconnectPreparationCancellation = cancellation;
                var task = PrepareReconnectAsync(_prepareReconnect, cancellation.Token);
                if (ReferenceEquals(_reconnect, recovery))
                    _reconnectPreparation = task;
            }
        }
        return true;
    }

    private void DialReconnect(ReconnectSchedule recovery)
    {
        try { StartConnection(ByteString.Empty, recovery.AttemptDeadline); }
        catch (IOException error) { Fail(error.Message); }
    }

    private static async Task<Exception?> PrepareReconnectAsync(Func<CancellationToken, Task> prepare, CancellationToken stop)
    {
        try
        {
            await prepare(stop).ConfigureAwait(false);
            return null;
        }
        catch (Exception error) { return error; }
    }

    private void StopReconnect()
    {
        _reconnect = null;
        _reconnectPreparation = null;
        if (_reconnectPreparationCancellation is { } cancellation)
        {
            _reconnectPreparationCancellation = null;
            _ = CancelPreparationAsync(cancellation);
        }
    }

    private static async Task CancelPreparationAsync(CancellationTokenSource cancellation)
    {
        using (cancellation)
        {
            try { await cancellation.CancelAsync().ConfigureAwait(false); }
            catch (AggregateException) { } // A user cancellation callback cannot revive the retired attempt.
        }
    }
}
