using System.Globalization;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Astra.Network;

namespace Astra.Game;

internal sealed class PoseCorrectionCache(string root, Uri origin, string account)
{
    private const int MaxPending = 32;
    private static readonly JsonSerializerOptions Json = new(JsonSerializerDefaults.Web)
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower,
    };

    private readonly string _directory = Path.Combine(root,
        Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(origin.AbsoluteUri + "\0" + account))));
    private Task _pendingWrite = Task.CompletedTask;
    private long _lastSample = Environment.TickCount64 - 1_000;

    internal void Record(BackendGrant grant, ulong epoch, uint actor, PoseCorrection correction)
    {
        var now = Environment.TickCount64;
        if (now - _lastSample < 1_000)
            return;
        _lastSample = now;

        var properties = JsonSerializer.SerializeToElement(new
        {
            Epoch = epoch.ToString(CultureInfo.InvariantCulture),
            Actor = actor,
            Map = grant.Map!.Key,
            MapRevision = grant.Map.Revision,
            SnapshotTick = correction.SnapshotTick.ToString(CultureInfo.InvariantCulture),
            MoveSequence = correction.MoveSequence.ToString(CultureInfo.InvariantCulture),
            correction.Proposed,
            correction.Accepted,
        }, Json);
        var observation = new BackendAnalyticsEvent(Guid.NewGuid().ToString("N"), "movement.pose_corrected",
            grant.Room.Mode, grant.Room.Id, DateTimeOffset.UtcNow, properties);
        _pendingWrite = _pendingWrite.ContinueWith(_ => Save(observation), TaskScheduler.Default);
    }

    internal async Task UploadAsync(BackendClient backend, CancellationToken stop)
    {
        await _pendingWrite.WaitAsync(stop).ConfigureAwait(false);
        var batch = await Task.Run(Read, stop).ConfigureAwait(false);
        if (batch.Count == 0)
            return;
        await backend.SubmitAnalyticsAsync(batch.Select(item => item.Event).ToArray(), stop).ConfigureAwait(false);
        // Once committed, remove only the files sent in that batch.
        await Task.Run(() =>
        {
            foreach (var item in batch)
                File.Delete(item.Path);
        }).ConfigureAwait(false);
    }

    private void Save(BackendAnalyticsEvent observation)
    {
        var stamp = observation.OccurredAt.UtcTicks.ToString("D19", CultureInfo.InvariantCulture);
        var path = Path.Combine(_directory, $"{stamp}-{observation.Id}.json");
        var temporary = path + ".tmp";
        try
        {
            Directory.CreateDirectory(_directory);
            File.WriteAllBytes(temporary, JsonSerializer.SerializeToUtf8Bytes(observation, Json));
            File.Move(temporary, path);
            foreach (var old in Files().Skip(MaxPending))
                File.Delete(old);
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
        finally
        {
            try { File.Delete(temporary); }
            catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
        }
    }

    private List<(string Path, BackendAnalyticsEvent Event)> Read()
    {
        var batch = new List<(string, BackendAnalyticsEvent)>();
        if (!Directory.Exists(_directory))
            return batch;
        foreach (var path in Files().Take(MaxPending))
        {
            try
            {
                if (JsonSerializer.Deserialize<BackendAnalyticsEvent>(File.ReadAllBytes(path), Json) is { } observation)
                    batch.Add((path, observation));
            }
            catch (Exception error) when (error is IOException or UnauthorizedAccessException or JsonException) { }
        }
        return batch;
    }

    private IOrderedEnumerable<string> Files() =>
        Directory.EnumerateFiles(_directory, "*.json").OrderByDescending(path => path, StringComparer.Ordinal);
}
