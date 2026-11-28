namespace Astra.Network;

public readonly record struct ProbeStatistics(ulong Sent, ulong Acknowledged, ulong Lost, int InFlight);

internal sealed class HeartbeatProbes(TimeSpan timeout)
{
    private readonly Queue<(ulong Nonce, double Sent)> _ordered = new();
    private readonly Dictionary<ulong, double> _pending = new();
    private ulong _sent, _acknowledged, _lost;

    internal ProbeStatistics Statistics => new(_sent, _acknowledged, _lost, _pending.Count);
    internal double? LastReceived { get; private set; }

    internal void Reset()
    {
        _ordered.Clear();
        _pending.Clear();
        _sent = _acknowledged = _lost = 0;
        LastReceived = null;
    }

    internal void Expire(double now)
    {
        while (_ordered.TryPeek(out var entry) && now - entry.Sent >= timeout.TotalSeconds)
        {
            _ordered.Dequeue();
            if (_pending.Remove(entry.Nonce))
                _lost++;
        }
    }

    internal void Sent(ulong nonce, double now)
    {
        _ordered.Enqueue((nonce, now));
        _pending.Add(nonce, now);
        _sent++;
    }

    internal bool Acknowledge(ulong nonce, double now, out double sent)
    {
        Expire(now);
        if (!_pending.Remove(nonce, out sent))
            return false;
        _acknowledged++;
        LastReceived = now;
        return true;
    }
}

internal sealed class SnapshotTiming(ClientOptions options)
{
    private uint _rate;
    private ulong _tick;
    private double _arrival;
    private double _extraDelay;
    private bool _hasInterval;

    internal double JitterSeconds { get; private set; }
    internal double DelaySeconds => options.InterpolationDelay.TotalSeconds + _extraDelay;

    internal void Reset(uint rate, ulong tick, double now)
    {
        _rate = rate;
        _tick = tick;
        _arrival = now;
        _hasInterval = false;
        JitterSeconds = _extraDelay = 0;
    }

    internal void Observe(ulong tick, double now)
    {
        if (tick <= _tick)
            return;
        // Welcome may be sent outside the regular snapshot schedule.
        if (_hasInterval)
        {
            var interval = (double)(tick - _tick) / _rate;
            var variation = Math.Min(1, Math.Abs(now - _arrival - interval));
            JitterSeconds += (variation - JitterSeconds) / 4;
        }
        _tick = tick;
        _arrival = now;
        _hasInterval = true;
    }

    internal void Advance(double elapsed, double roundTripJitter)
    {
        if (!options.AdaptInterpolationToJitter)
            return;
        var desired = Math.Min(options.MaxAdaptiveInterpolationDelay.TotalSeconds,
            Math.Max(2 * JitterSeconds, roundTripJitter));
        // Release extra delay gradually to avoid a forward jump in render time.
        _extraDelay = Math.Max(desired, _extraDelay - Math.Max(0, elapsed) * 0.25);
    }
}
