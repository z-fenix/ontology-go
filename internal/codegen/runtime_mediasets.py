# ---------------------------------------------------------------------------
# Multimodal Media Sets Runtime (emitted only when Media Sets are in SDK scope)
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class MediaSet:
    id: str
    org_id: str
    ontology: str
    api_name: str
    display_name: str
    embedding_dim: int
    document_count: int
    chunk_count: int
    created_at: str
    updated_at: str
    description: Optional[str] = None
    markings: Tuple[str, ...] = ()
    created_by: Optional[str] = None


@dataclass(frozen=True)
class MediaDocument:
    id: str
    org_id: str
    media_set_id: str
    ontology: str
    filename: str
    version_num: int
    content_type: str
    file_ext: str
    byte_size: int
    sha256: str
    page_count: int
    chunk_count: int
    embedding_mode: str
    status: str
    created_at: str
    updated_at: str
    logical_doc_key: Optional[str] = None
    object_type: Optional[str] = None
    object_pk: Optional[str] = None
    markings: Tuple[str, ...] = ()
    error_message: Optional[str] = None
    uploaded_by: Optional[str] = None


@dataclass(frozen=True)
class MediaChunkHit:
    chunk_id: str
    media_set_id: str
    media_set_name: str
    document_id: str
    filename: str
    chunk_index: int
    content: str
    source_locator: str
    citation: str
    score: float
    page_number: int = 0
    sheet_name: Optional[str] = None
    row_range: Optional[str] = None
    object_type: Optional[str] = None
    object_pk: Optional[str] = None
    markings: Tuple[str, ...] = ()
    vector_score: float = 0.0
    text_score: float = 0.0


@dataclass(frozen=True)
class MediaSearchResponse:
    query: str
    mode: str
    hits: List[MediaChunkHit]
    embedding_mode: Optional[str] = None


class MediaSetsAPI:
    """Client operations for governed Media Sets document upload & pgvector/hybrid RAG search (/media-sets)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def list_sets(self) -> List[MediaSet]:
        d = self._t.request("query", "GET", "/media-sets")
        out: List[MediaSet] = []
        for x in (_dict(y) for y in _list(d.get("mediaSets"))):
            out.append(MediaSet(
                id=str(x.get("id", "")),
                org_id=str(x.get("orgId", "")),
                ontology=str(x.get("ontology", "")),
                api_name=str(x.get("apiName", "")),
                display_name=str(x.get("displayName", "")),
                embedding_dim=_int(x.get("embeddingDim")),
                document_count=_int(x.get("documentCount")),
                chunk_count=_int(x.get("chunkCount")),
                created_at=str(x.get("createdAt", "")),
                updated_at=str(x.get("updatedAt", "")),
                description=_str(x.get("description")),
                markings=tuple(str(m) for m in _list(x.get("markings"))),
                created_by=_str(x.get("createdBy")),
            ))
        return out

    def upload(self, media_set_id: str, filename: str, *, text_content: Optional[str] = None,
               content_bytes: Optional[bytes] = None, content_base64: Optional[str] = None,
               content_type: Optional[str] = None, logical_doc_key: Optional[str] = None,
               change_summary: Optional[str] = None, object_type: Optional[str] = None,
               object_pk: Optional[str] = None, markings: Sequence[str] = (),
               embedding_mode: Optional[str] = None, metadata: Optional[JSONObject] = None) -> MediaDocument:
        """Uploads and indexes a document into a governed Media Set."""
        body: JSONObject = {"filename": filename}
        if content_type:
            body["contentType"] = content_type
        if logical_doc_key:
            body["logicalDocKey"] = logical_doc_key
        if change_summary:
            body["changeSummary"] = change_summary
        if object_type:
            body["objectType"] = object_type
        if object_pk:
            body["objectPk"] = object_pk
        if markings:
            body["markings"] = list(markings)
        if embedding_mode:
            body["embeddingMode"] = embedding_mode
        if metadata:
            body["metadata"] = dict(metadata)
        if content_base64 is not None:
            body["contentBase64"] = content_base64
        elif content_bytes is not None:
            body["contentBase64"] = base64.b64encode(content_bytes).decode("ascii")
        elif text_content is not None:
            body["textContent"] = text_content
        hdrs = {"X-Embedding-Mode": embedding_mode} if embedding_mode else None
        d = self._t.request("query", "POST", "/media-sets/" + _q(media_set_id) + "/documents", body, hdrs)
        return MediaDocument(
            id=str(d.get("id", "")),
            org_id=str(d.get("orgId", "")),
            media_set_id=str(d.get("mediaSetId", media_set_id)),
            ontology=str(d.get("ontology", "")),
            filename=str(d.get("filename", filename)),
            version_num=_int(d.get("versionNum")),
            content_type=str(d.get("contentType", "")),
            file_ext=str(d.get("fileExt", "")),
            byte_size=_int(d.get("byteSize")),
            sha256=str(d.get("sha256", "")),
            page_count=_int(d.get("pageCount")),
            chunk_count=_int(d.get("chunkCount")),
            embedding_mode=str(d.get("embeddingMode", "")),
            status=str(d.get("status", "")),
            created_at=str(d.get("createdAt", "")),
            updated_at=str(d.get("updatedAt", "")),
            logical_doc_key=_str(d.get("logicalDocKey")),
            object_type=_str(d.get("objectType")),
            object_pk=_str(d.get("objectPk")),
            markings=tuple(str(m) for m in _list(d.get("markings"))),
            error_message=_str(d.get("errorMessage")),
            uploaded_by=_str(d.get("uploadedBy")),
        )

    def search(self, query: str, *, media_set_id: Optional[str] = None, object_type: Optional[str] = None,
               object_pk: Optional[str] = None, mode: Optional[str] = None,
               embedding_mode: Optional[str] = None, top_k: Optional[int] = None) -> MediaSearchResponse:
        body: JSONObject = {"query": query}
        if media_set_id:
            body["mediaSetId"] = media_set_id
        if object_type:
            body["objectType"] = object_type
        if object_pk:
            body["objectPk"] = object_pk
        if mode:
            body["mode"] = mode
        if embedding_mode:
            body["embeddingMode"] = embedding_mode
        if top_k is not None:
            body["topK"] = top_k
        hdrs = {"X-Embedding-Mode": embedding_mode} if embedding_mode else None
        d = self._t.request("query", "POST", "/media-sets/search", body, hdrs)
        hits = [
            MediaChunkHit(
                chunk_id=str(h.get("chunkId", "")),
                media_set_id=str(h.get("mediaSetId", "")),
                media_set_name=str(h.get("mediaSetName", "")),
                document_id=str(h.get("documentId", "")),
                filename=str(h.get("filename", "")),
                chunk_index=_int(h.get("chunkIndex")),
                content=str(h.get("content", "")),
                source_locator=str(h.get("sourceLocator", "")),
                citation=str(h.get("citation", "")),
                score=_float(h.get("score")),
                page_number=_int(h.get("pageNumber")),
                sheet_name=_str(h.get("sheetName")),
                row_range=_str(h.get("rowRange")),
                object_type=_str(h.get("objectType")),
                object_pk=_str(h.get("objectPk")),
                markings=tuple(str(m) for m in _list(h.get("markings"))),
                vector_score=_float(h.get("vectorScore")),
                text_score=_float(h.get("textScore")),
            )
            for h in (_dict(x) for x in _list(d.get("hits")))
        ]
        return MediaSearchResponse(
            query=str(d.get("query", query)),
            mode=str(d.get("mode", "")),
            hits=hits,
            embedding_mode=_str(d.get("embeddingMode")),
        )


MediaAPI = MediaSetsAPI
