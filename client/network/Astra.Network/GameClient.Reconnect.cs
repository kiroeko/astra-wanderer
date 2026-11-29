using Google.Protobuf;

namespace Astra.Network;

public sealed record RoomReconnectTarget(string Address, bool AllowDirectIp, string? ExpectedUdpHost, string AuthorityGeneration);

public sealed partial class GameClient
{
    private readonly Func<CancellationToken, Task>? _prepareReconnect;
    private readonly Func<CancellationToken, Task<RoomReconnectTarget?>>? _resolveReconnect;
    private ReconnectSchedule? _reconnect;
    private Task<ReconnectPreparation>? _reconnectPreparation;
    private CancellationTokenSource? _reconnectPreparationCancellation;
    private RoomReconnectTarget? _reconnectTarget;
    private string _authorityGeneration = "";
    private string? _expectedUdpHost;

    /// <summary>True during automatic backoff, preparation, connection and room admission.</summary>
    public bool IsReconnecting => _reconnect is not null;

    /// <summary>Started attempts in the latest automatic recovery, including after it ends. An explicit connection operation resets the count.</summary>
    public int ReconnectAttempts { get; private set; }

    private void ConnectionLost(string error, double now, bool retryable)
    {
        if (retryable && (IsReconnecting || State == ClientState.Active && CanResume && _options.Reconnect is not null))
        {
            if (_reconnect is null)
                BeginReconnect(now);
            Error = error;
            CloseTransport();
            if (_reconnect!.Schedule(now))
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

    private void BeginReconnect(double now)
    {
        _reconnect = new ReconnectSchedule(_options.Reconnect!, now);
        ReconnectAttempts = 0;
        State = ClientState.Reconnecting;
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
            {
                if (_resolveReconnect is null)
                    Fail("Reconnect preparation timed out.");
                else
                {
                    CancelPreparation();
                    recovery.AwaitAuthority(now);
                }
            }
            else if (preparation.IsCompleted)
            {
                _reconnectPreparation = null;
                _reconnectPreparationCancellation?.Dispose();
                _reconnectPreparationCancellation = null;
                var result = preparation.GetAwaiter().GetResult();
                if (result.Error is not null)
                    Fail($"Reconnect preparation failed: {result.Error.Message}", invalidateResume: _resolveReconnect is not null &&
                        result.Error is BackendException { Status: System.Net.HttpStatusCode.NotFound or System.Net.HttpStatusCode.Forbidden or System.Net.HttpStatusCode.Unauthorized });
                else if (_resolveReconnect is not null && result.Target is null)
                    recovery.AwaitAuthority(now);
                else
                    DialReconnect(recovery, result.Target);
            }
            return true;
        }

        if (recovery.TryBegin(now))
        {
            if (_prepareReconnect is null && _resolveReconnect is null)
                DialReconnect(recovery, null);
            else
            {
                var cancellation = new CancellationTokenSource();
                _reconnectPreparationCancellation = cancellation;
                var task = PrepareReconnectAsync(cancellation.Token);
                if (ReferenceEquals(_reconnect, recovery))
                    _reconnectPreparation = task;
            }
        }
        return true;
    }

    private void DialReconnect(ReconnectSchedule recovery, RoomReconnectTarget? target)
    {
        if (target is not null && (!ValidAuthorityGeneration(target.AuthorityGeneration) ||
            string.IsNullOrEmpty(target.Address) || target.Address.Contains('\0') || target.AllowDirectIp != _options.AllowDirectIp ||
            !target.AllowDirectIp && string.IsNullOrEmpty(target.ExpectedUdpHost)))
        {
            Fail("The control plane returned an invalid room endpoint.", invalidateResume: true);
            return;
        }
        _reconnectTarget = target;
        ReconnectAttempts = recovery.Attempts;
        try { StartConnection(ByteString.Empty, recovery.AttemptDeadline); }
        catch (IOException error) { ConnectionLost(error.Message, _time.Elapsed.TotalSeconds, _resolveReconnect is not null); }
    }

    private static bool ValidAuthorityGeneration(string? value) => value is { Length: > 0 and <= 64 } && value.All(char.IsAsciiLetterOrDigit);

    private async Task<ReconnectPreparation> PrepareReconnectAsync(CancellationToken stop)
    {
        try
        {
            if (_resolveReconnect is not null)
                return new(await _resolveReconnect(stop).ConfigureAwait(false), null);
            await _prepareReconnect!(stop).ConfigureAwait(false);
            return default;
        }
        catch (Exception error) { return new(null, error); }
    }

    private void StopReconnect()
    {
        _reconnect = null;
        _reconnectTarget = null;
        CancelPreparation();
    }

    private void CancelPreparation()
    {
        _reconnectPreparation = null;
        if (_reconnectPreparationCancellation is { } cancellation)
        {
            _reconnectPreparationCancellation = null;
            _ = CancelPreparationAsync(cancellation);
        }
    }

    private readonly record struct ReconnectPreparation(RoomReconnectTarget? Target, Exception? Error);

    private static async Task CancelPreparationAsync(CancellationTokenSource cancellation)
    {
        using (cancellation)
        {
            try { await cancellation.CancelAsync().ConfigureAwait(false); }
            catch (AggregateException) { } // A user cancellation callback cannot revive the retired attempt.
        }
    }
}
