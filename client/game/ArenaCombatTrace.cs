using System.Diagnostics;
using System.Globalization;
using System.Text.Json;
using System.Text.Json.Serialization;
using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

internal sealed class ArenaCombatTrace(string path)
{
    private const int MaxEntries = 1024;
    private static readonly JsonSerializerOptions Json = new()
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower,
        DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull,
    };
    private readonly long _started = Stopwatch.GetTimestamp();
    private readonly Queue<(long Time, Entry Record)> _entries = new();

    internal readonly record struct Key(ActionTraceRoom Scope, uint Actor, ulong Sequence);
    internal readonly record struct Stamp(long Timestamp, ulong Frame);

    internal static Stamp Now() => new(Stopwatch.GetTimestamp(), Engine.GetProcessFrames());

    internal void RecordSdk(ActionTracePoint point, GameClient client)
    {
        if (point.Kind != 1)
            return;
        var stage = point.Stage switch
        {
            ActionTraceStage.Queued => "queued",
            ActionTraceStage.TransportAccepted => "transport_accepted",
            ActionTraceStage.Receipt => "receipt",
            _ => throw new ArgumentOutOfRangeException(nameof(point)),
        };
        Record(new Key(point.Room, point.Actor, point.Sequence), stage,
            new Stamp(point.Timestamp, Engine.GetProcessFrames()), point.Tick, point.IssuedTick, point.Code,
            roundTripMs: point.Stage == ActionTraceStage.Receipt ? client.RoundTripMilliseconds : null);
    }

    internal void Record(Key key, string stage, Stamp stamp, ulong tick = 0, ulong issuedTick = 0,
        ResultCode? code = null, uint? target = null, string? source = null, double? roundTripMs = null)
    {
        var elapsedNs = (long)((stamp.Timestamp - _started) * (1_000_000_000d / Stopwatch.Frequency));
        if (_entries.Count == MaxEntries)
            _entries.Dequeue();
        _entries.Enqueue((elapsedNs, new Entry("client", stage, key.Scope.Room, Decimal(key.Scope.Epoch), key.Actor,
            Decimal(key.Sequence), Decimal(elapsedNs), tick == 0 ? null : Decimal(tick),
            issuedTick == 0 ? null : Decimal(issuedTick), 1, (int?)code, stamp.Frame, key.Scope.AuthorityGeneration,
            target, source, roundTripMs)));
    }

    internal void TrackDraw(ArenaFighter fighter, Key key, ulong tick = 0, uint? target = null) =>
        fighter.TraceNextWindupDraw(() => Record(key, "windup_drawn", Now(), tick, target: target));

    internal bool HasStage(string stage) => _entries.Any(entry => entry.Record.Stage == stage);

    // Flush after the play window so filesystem and console latency stay outside the sample.
    internal void Flush()
    {
        try
        {
            using var stream = File.Open(path, FileMode.CreateNew, System.IO.FileAccess.Write, FileShare.Read);
            using var writer = new StreamWriter(stream);
            foreach (var entry in _entries.OrderBy(entry => entry.Time))
                writer.WriteLine(JsonSerializer.Serialize(entry.Record, Json));
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException or ArgumentException or NotSupportedException)
        {
            GD.PushError($"Could not write the combat trace: {error.Message}");
        }
    }

    private static string Decimal(ulong value) => value.ToString(CultureInfo.InvariantCulture);
    private static string Decimal(long value) => value.ToString(CultureInfo.InvariantCulture);

    private sealed record Entry(string Side, string Stage, string Room, string Epoch, uint Actor, string Sequence,
        string TimeNs, string? Tick, string? IssuedTick, uint Kind, int? Code, ulong Frame, string AuthorityGeneration,
        uint? Target, string? InputSource, double? RoundTripMs);
}
