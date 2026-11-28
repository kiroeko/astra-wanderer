using Astra.Network;

internal static class ReconnectPolicyChecks
{
    internal static void Run()
    {
        CheckAttemptCountAndBackoff();
        CheckDeadline();
        CheckConfiguration();
        CheckNativeReasons();
        Console.WriteLine("Automatic reconnect backoff, time budgets and native reason classification passed.");
    }

    private static void CheckAttemptCountAndBackoff()
    {
        var schedule = new ReconnectSchedule(new ReconnectPolicy
        {
            MaxAttempts = 4,
            MaxDuration = TimeSpan.FromSeconds(30),
            InitialDelay = TimeSpan.FromMilliseconds(500),
            MaxDelay = TimeSpan.FromSeconds(2),
        }, 10);

        Require(schedule.Schedule(10) && !schedule.TryBegin(10.25) && schedule.TryBegin(10.5) &&
            schedule.Attempts == 1 && schedule.AttemptDeadline == 13.5, "Initial reconnect backoff or attempt deadline is wrong.");
        Require(schedule.Schedule(11) && !schedule.TryBegin(11.5) && schedule.TryBegin(12),
            "The reconnect delay did not double after the first attempt.");
        Require(schedule.Schedule(13) && !schedule.TryBegin(14) && schedule.TryBegin(15),
            "The third reconnect attempt lost its exponential backoff.");
        Require(schedule.Schedule(16) && schedule.TryBegin(18) && schedule.Attempts == 4,
            "The final reconnect delay exceeded its configured cap.");
        Require(!schedule.Schedule(19) && !schedule.TryBegin(22), "Reconnect exceeded its attempt limit.");
    }

    private static void CheckDeadline()
    {
        var schedule = new ReconnectSchedule(new ReconnectPolicy
        {
            MaxDuration = TimeSpan.FromSeconds(2),
            InitialDelay = TimeSpan.FromMilliseconds(500),
        }, 10);

        Require(schedule.Schedule(10) && schedule.TryBegin(10.5) && schedule.AttemptDeadline == 12,
            "The total recovery deadline did not cap the attempt timeout.");
        Require(!schedule.Expired(11.5) && schedule.Expired(12), "The total recovery deadline was not monotone.");
        Require(!schedule.Schedule(11) && !schedule.TryBegin(12), "Recovery scheduled an attempt outside its remaining budget.");

        var immediate = new ReconnectSchedule(new ReconnectPolicy { InitialDelay = TimeSpan.Zero }, 10);
        Require(immediate.Schedule(10) && immediate.TryBegin(10), "The policy did not permit explicit zero-delay recovery.");
    }

    private static void CheckConfiguration()
    {
        Require(new ClientOptions().Reconnect is null, "Automatic recovery must be opt-in for the room SDK.");
        ReconnectPolicy[] invalid =
        [
            new() { MaxAttempts = 0 },
            new() { MaxDuration = TimeSpan.Zero },
            new() { AttemptTimeout = TimeSpan.Zero },
            new() { InitialDelay = TimeSpan.FromMilliseconds(-1) },
            new() { MaxDelay = TimeSpan.Zero },
        ];
        foreach (var policy in invalid)
        {
            try
            {
                using var client = new GameClient(new ClientOptions { Reconnect = policy });
            }
            catch (ArgumentOutOfRangeException)
            {
                continue;
            }
            throw new InvalidOperationException("Invalid reconnect policy passed client validation.");
        }
    }

    private static void CheckNativeReasons()
    {
        Require(ReconnectSchedule.IsTransportTimeout(4001) && ReconnectSchedule.IsTransportTimeout(5003),
            "A GameNetworkingSockets connection timeout did not qualify for reconnect.");
        foreach (var reason in new[] { 0, 1000, 2001, 2002, 4000, 4002, 5002 })
            Require(!ReconnectSchedule.IsTransportTimeout(reason), $"Unexpected reconnect after native reason {reason}.");
        foreach (var reason in new[] { 1000, 2001, 2002 })
            Require(ReconnectSchedule.IsApplicationClose(reason), $"Native application close {reason} left the seat resumable.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
