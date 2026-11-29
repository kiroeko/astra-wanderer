namespace Astra.Network;

/// <summary>Bounds automatic recovery of an established room seat.</summary>
public sealed record ReconnectPolicy
{
    public int MaxAttempts { get; init; } = 4;
    public TimeSpan MaxDuration { get; init; } = TimeSpan.FromSeconds(12);
    public TimeSpan InitialDelay { get; init; } = TimeSpan.FromMilliseconds(250);
    public TimeSpan MaxDelay { get; init; } = TimeSpan.FromSeconds(2);
    public TimeSpan AttemptTimeout { get; init; } = TimeSpan.FromSeconds(3);

    internal void Validate()
    {
        if (MaxAttempts < 1 || MaxDuration <= TimeSpan.Zero || AttemptTimeout <= TimeSpan.Zero ||
            InitialDelay < TimeSpan.Zero || MaxDelay < InitialDelay)
            throw new ArgumentOutOfRangeException(nameof(ReconnectPolicy));
    }
}

internal sealed class ReconnectSchedule(ReconnectPolicy policy, double startedAt)
{
    private readonly double _deadline = startedAt + policy.MaxDuration.TotalSeconds;
    private double _nextAttempt;
    internal int Attempts { get; private set; }
    internal double AttemptDeadline { get; private set; }

    internal bool Expired(double now) => now >= _deadline;

    internal bool Schedule(double now)
    {
        var delay = Math.Min(policy.MaxDelay.TotalSeconds, Math.ScaleB(policy.InitialDelay.TotalSeconds, Attempts));
        _nextAttempt = now + delay;
        return Attempts < policy.MaxAttempts && _nextAttempt < _deadline;
    }

    internal bool TryBegin(double now)
    {
        if (now < _nextAttempt || Expired(now) || Attempts >= policy.MaxAttempts)
            return false;
        AttemptDeadline = Math.Min(_deadline, now + policy.AttemptTimeout.TotalSeconds);
        Attempts++;
        return true;
    }

    // A control-plane poll which found no ready host has not used a UDP attempt.
    internal void AwaitAuthority(double now)
    {
        Attempts--;
        _nextAttempt = now + 0.5;
    }

    // GameNetworkingSockets Remote_Timeout and Misc_Timeout. Bridge closes
    // use the application reason range and cannot collide with these values.
    internal static bool IsTransportTimeout(int reason) => reason is 4001 or 5003;
    internal static bool IsApplicationClose(int reason) => reason is 1000 or 2001 or 2002;
}
