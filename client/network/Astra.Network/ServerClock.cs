namespace Astra.Network;

internal sealed class ServerClock(uint tickRate, uint snapshotInterval, ulong tick, double now)
{
    private readonly uint _advanceLimit = Math.Max(3 * snapshotInterval, tickRate / 2);
    private ulong _observed = tick;
    private double _anchorTime = now;
    private double _anchorTick = tick;
    private double _lastEstimate = tick;
    private bool _hasSample;
    private ulong _latestPong = tick;

    internal double RttSeconds { get; private set; }
    internal double JitterSeconds { get; private set; }

    internal void Observe(ulong tick, double now)
    {
        _observed = Math.Max(_observed, tick);
        if (Raw(now) < tick)
        {
            _anchorTime = now;
            _anchorTick = tick;
        }
    }

    internal void Pong(ulong serverTick, double sent, double received)
    {
        var sample = received - sent;
        if (sample <= 0)
            return;
        if (_hasSample)
        {
            JitterSeconds += (Math.Abs(sample - RttSeconds) - JitterSeconds) / 4;
            RttSeconds += (sample - RttSeconds) / 8;
        }
        else
        {
            RttSeconds = sample;
            _hasSample = true;
        }
        if (serverTick < _latestPong)
            return;
        _latestPong = serverTick;
        var current = Math.Clamp(Raw(received), _observed, _observed + _advanceLimit);
        _observed = Math.Max(_observed, serverTick);
        var inferred = Math.Max(_observed, serverTick + RttSeconds * tickRate / 2);
        _anchorTick = current + (inferred - current) / 4;
        _anchorTime = received;
    }

    internal double Estimate(double now)
    {
        var estimate = Math.Clamp(Raw(now), _observed, _observed + _advanceLimit);
        _lastEstimate = Math.Max(_lastEstimate, estimate);
        return _lastEstimate;
    }

    private double Raw(double now) => _anchorTick + (now - _anchorTime) * tickRate;
}
