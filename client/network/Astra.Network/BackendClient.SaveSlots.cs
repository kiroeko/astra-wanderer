using System.Text.Json;
using System.Text.Json.Serialization;

namespace Astra.Network;

public sealed record BackendSaveSlotMetadata(int Slot, string Revision, DateTimeOffset UpdatedAt);
public sealed record BackendSaveSlot(int Slot, string Revision, DateTimeOffset UpdatedAt, JsonElement Value);

public sealed partial class BackendClient
{
    public async Task<BackendSaveSlotMetadata[]> ListSaveSlotsAsync(CancellationToken stop = default) =>
        (await AuthorizedAsync<SaveSlotDirectory>(HttpMethod.Get, "v1/save-slots", null, stop)).Slots;

    public Task<BackendSaveSlot> ReadSaveSlotAsync(int slot, CancellationToken stop = default) =>
        AuthorizedAsync<BackendSaveSlot>(HttpMethod.Get, SaveSlotPath(slot), null, stop);

    /// <summary>Creates a vacant slot, or replaces its value when the supplied revision matches.</summary>
    public Task<BackendSaveSlot> WriteSaveSlotAsync(int slot, JsonElement value, string? revision = null,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendSaveSlot>(HttpMethod.Put, SaveSlotPath(slot), new SaveSlotWrite(value, revision), stop);

    public async Task DeleteSaveSlotAsync(int slot, string revision, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, SaveSlotPath(slot) + $"?revision={Uri.EscapeDataString(revision)}", null, stop);

    private static string SaveSlotPath(int slot) => FormattableString.Invariant($"v1/save-slots/{slot}");

    private sealed record SaveSlotDirectory(BackendSaveSlotMetadata[] Slots);
    private sealed record SaveSlotWrite([property: JsonConverter(typeof(SaveSlotValueConverter))] JsonElement Value,
        [property: JsonIgnore(Condition = JsonIgnoreCondition.WhenWritingNull)] string? Revision);

    private sealed class SaveSlotValueConverter : JsonConverter<JsonElement>
    {
        public override JsonElement Read(ref Utf8JsonReader reader, Type typeToConvert, JsonSerializerOptions options) =>
            throw new NotSupportedException("Save slot write requests are outbound only.");

        public override void Write(Utf8JsonWriter writer, JsonElement value, JsonSerializerOptions options) =>
            // Keep the bytes of a loaded value intact so additional escaping cannot exceed the slot limit.
            writer.WriteRawValue(value.GetRawText(), skipInputValidation: true);
    }
}
