package storage

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	elasticsearch8 "github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/typedapi/core/search"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/conflicts"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/operator"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/refresh"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/sortorder"
	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/gdexlab/go-render/render"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

//go:embed migrations/metadata
var metadataMigrationFS embed.FS

// ErrDocumentChanged: SaveIfUnchanged found the document changed since it
// was read.
var ErrDocumentChanged = errors.New("metadata document changed since it was read")

// ErrEmbeddingWithoutVector: a meme to save has an embedding without its
// vector, as a document read without its vectors would have. Saving it would
// drop the meme from vector search and duplicate detection.
var ErrEmbeddingWithoutVector = errors.New("embedding without a vector")

func checkEmbeddingVectors(file *entity.ElasticImageMetaData) error {
	for i, emb := range file.EmbeddingList {
		if len(emb.Data) == 0 {
			return fmt.Errorf("save meme %s: embedding %d: %w", file.ImageId, i, ErrEmbeddingWithoutVector)
		}
	}
	return nil
}

const imageIdField = "ImageId"
const createdField = "Created"
const scoreField = "_score"
const tagsField = "Tags"
const tagsTextField = "Tags.text"

// sort field slices used to build / extract sort keys
var sortFieldsCreated = []string{createdField}
var sortFieldsScore = []string{scoreField, imageIdField}
var sortFieldsImageId = []string{imageIdField}

// hybridKnnK is the number of nearest neighbours taken by hybrid search; it must
// not depend on page size, otherwise search_after pages past the kNN set are empty.
const hybridKnnK = 500

// extractSortKey builds an ElasticSortKey from the last hit's Sort values,
// using sortFields to name the values in order.
func extractSortKey(resp *search.Response) entity.ElasticSortKey {
	hits := resp.Hits.Hits
	if len(hits) == 0 {
		return nil
	}

	lastSortValues := hits[len(hits)-1].Sort
	if len(lastSortValues) == 0 {
		return nil
	}
	key := make(entity.ElasticSortKey, len(lastSortValues))
	for i := range lastSortValues {
		if i < len(lastSortValues) {
			key[i] = fmt.Sprint(lastSortValues[i])
		}
	}
	return key
}

// buildSortOptions constructs a SortOptions with every field sorted by order.
func buildSortOptions(fields []string, order sortorder.SortOrder) []types.SortCombinations {
	combinations := make([]types.SortCombinations, len(fields))
	for i, field := range fields {
		sortId := types.NewSortOptions()
		fieldSort := *types.NewFieldSort()
		fieldSort.Order = helper.Addr(order)
		sortId.SortOptions[field] = fieldSort
		combinations[i] = sortId
	}
	return combinations
}

// searchAfterValues returns sort values from a sort key in field order,
// ready to pass to SearchAfter(...).
func searchAfterValues(sortKey entity.ElasticSortKey) []types.FieldValue {
	if sortKey == nil {
		return nil
	}
	vals := make([]types.FieldValue, 0, len(sortKey))
	for _, field := range sortKey {
		vals = append(vals, field)
	}
	return vals
}

type MetadataStorageService interface {
	Save(ctx context.Context, file *entity.ElasticImageMetaData) error

	GetAll(
		ctx context.Context,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	// List pages through the memes matching filter, ordered by ImageId.
	List(
		ctx context.Context,
		filter entity.ListFilter,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	GetById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*entity.ElasticImageMetaData, error)

	GetByAccountIdOrderByCreated(
		ctx context.Context,
		accountIds []uuid.UUID,
		filter entity.SearchFilter,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	// SearchHybridOrderByScore matches query against the extracted text and
	// the tags (a tag match is boosted by tagBoost), combined with a kNN
	// search on the embedding.
	SearchHybridOrderByScore(
		ctx context.Context,
		accountIds []uuid.UUID,
		query string,
		embedding entity.EmbeddingItem,
		fuzziness string,
		tagBoost float32,
		filter entity.SearchFilter,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	GetDuplicatesByHash(
		ctx context.Context,
		accountIds []uuid.UUID,
		hash string,
		excludeIds []uuid.UUID,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	// GetDuplicatesByEmbeddingOrderByImageId finds memes of memeType only: an
	// image is never a duplicate of a video, nor a video of an image.
	GetDuplicatesByEmbeddingOrderByImageId(
		ctx context.Context,
		accountIds []uuid.UUID,
		memeType entity.MetadataType,
		embedding entity.EmbeddingItem,
		excludeIds []uuid.UUID,
		threshold float64,
		sortKey entity.ElasticSortKey,
		pageSize int,
	) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)

	// SaveIfUnchanged saves a document read by GetById only if nobody
	// changed it since; otherwise it returns ErrDocumentChanged.
	SaveIfUnchanged(ctx context.Context, file *entity.ElasticImageMetaData) error

	DeleteById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error
	DeleteByAccountId(ctx context.Context, accountIds []uuid.UUID) error

	GetRandom(ctx context.Context, accountIds []uuid.UUID, metadataType *entity.MetadataType) (*entity.ElasticImageMetaData, error)

	// RenameTag renames a tag in every meme of every account.
	RenameTag(ctx context.Context, oldName string, newName string) error
	// RemoveTag removes a tag from every meme of every account.
	RemoveTag(ctx context.Context, name string) error
}

type ElasticMetadataStorageServiceImpl struct {
	*ElasticMigrator

	client    *elasticsearch8.TypedClient
	indexName string
	validate  *validator.Validate
	slogger   *slog.Logger
	// source is the _source option of every search: on Elasticsearch 9 and
	// later it asks for the dense vectors, which exclude_source_vectors
	// leaves out by default; a document read without them and saved back
	// would lose them. nil (the default) on 8, which returns them.
	source types.SourceConfig
}

func (e *ElasticMetadataStorageServiceImpl) GetByAccountIdOrderByCreated(
	ctx context.Context,
	accountIds []uuid.UUID,
	filter entity.SearchFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	e.slogger.InfoContext(ctx, "ElasticMetadataStorageServiceImpl.searchByAccountId start",
		"sortKey", sortKey,
		"pageSize", pageSize,
	)

	q := types.NewQuery()
	q.Bool = types.NewBoolQuery()
	q.Bool.Filter = append([]types.Query{*e.accountIdsQuery(accountIds)}, e.filterQueries(filter)...)

	result, err := e.runQuery(ctx, q, pageSize, sortKey)
	if err != nil {
		return nil, nil, err
	}

	e.slogger.InfoContext(ctx, "ElasticMetadataStorageServiceImpl.searchByAccountId end", "count", len(result.Hits.Hits))

	results, err := e.unmarshalResults(result)
	if err != nil {
		return nil, nil, fmt.Errorf("search_pipeline by account id failed: accountIds=%v  sortKey=%v: %w", accountIds, sortKey, err)
	}

	return results, extractSortKey(result), nil
}

func (e *ElasticMetadataStorageServiceImpl) runQuery(ctx context.Context, q *types.Query, pageSize int, sortKey entity.ElasticSortKey) (*search.Response, error) {
	searchRequest := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(q).
		Sort(buildSortOptions(sortFieldsCreated, sortorder.Desc)...).
		Size(pageSize)

	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchRequest = searchRequest.SearchAfter(vals...)
	}

	result, err := searchRequest.Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("elastic: failed to search_pipeline: response=%s : %w", render.Render(result), err)
	}
	return result, err
}

func (e *ElasticMetadataStorageServiceImpl) GetAll(
	ctx context.Context,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	return e.getAll(ctx, sortKey, pageSize)
}

// GetAllWithVectors is GetAll, for the metadata copy: every read returns the
// vectors.
func (e *ElasticMetadataStorageServiceImpl) GetAllWithVectors(
	ctx context.Context,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	return e.getAll(ctx, sortKey, pageSize)
}

func (e *ElasticMetadataStorageServiceImpl) getAll(
	ctx context.Context,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	e.slogger.InfoContext(ctx, "ElasticMetadataStorageServiceImpl.GetAll start",
		"sortKey", sortKey,
		"pageSize", pageSize,
	)

	searchRequest := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Sort(buildSortOptions(sortFieldsImageId, sortorder.Asc)...).
		Size(pageSize)

	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchRequest = searchRequest.SearchAfter(vals...)
	}

	result, err := searchRequest.Do(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("GetAll query failed: response=%s : %w", render.Render(result), err)
	}

	results, err := e.unmarshalResults(result)
	if err != nil {
		return nil, nil, fmt.Errorf("GetAll unmarshall failed: %w", err)
	}

	e.slogger.InfoContext(ctx, "ElasticMetadataStorageServiceImpl.GetAll end", "count", len(results))
	return results, extractSortKey(result), nil
}

func (e *ElasticMetadataStorageServiceImpl) List(
	ctx context.Context,
	filter entity.ListFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	boolQuery := types.NewBoolQuery()
	if tq := e.typeQuery(filter.Type); tq != nil {
		boolQuery.Filter = append(boolQuery.Filter, *tq)
	}
	if filter.AccountId != nil {
		boolQuery.Filter = append(boolQuery.Filter, *e.accountIdsQuery([]uuid.UUID{*filter.AccountId}))
	}
	if filter.Untagged {
		boolQuery.MustNot = append(boolQuery.MustNot, types.Query{Exists: &types.ExistsQuery{Field: tagsField}})
	}

	searchRequest := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(&types.Query{Bool: boolQuery}).
		Sort(buildSortOptions(sortFieldsImageId, sortorder.Asc)...).
		Size(pageSize)
	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchRequest = searchRequest.SearchAfter(vals...)
	}

	result, err := searchRequest.Do(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("List query failed: response=%s : %w", render.Render(result), err)
	}
	results, err := e.unmarshalResults(result)
	if err != nil {
		return nil, nil, fmt.Errorf("List unmarshall failed: %w", err)
	}
	return results, extractSortKey(result), nil
}

func (e *ElasticMetadataStorageServiceImpl) GetDuplicatesByEmbeddingOrderByImageId(
	ctx context.Context,
	accountIds []uuid.UUID,
	memeType entity.MetadataType,
	embedding entity.EmbeddingItem,
	excludeIds []uuid.UUID,
	threshold float64,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	e.slogger.InfoContext(ctx, "GetDuplicatesByEmbeddingOrderByImageId start", "pageSize", pageSize, "type", memeType)

	knnQuery := e.embeddingV1KnnAllQueryWithFilters(embedding,
		[]types.Query{*e.accountIdsQuery(accountIds), *e.typeQuery(&memeType)}, pageSize)
	if len(excludeIds) > 0 {
		excludeQ := types.NewQuery()
		excludeQ.Ids = types.NewIdsQuery()
		excludeQ.Ids.Values = make([]string, len(excludeIds))
		for i, id := range excludeIds {
			excludeQ.Ids.Values[i] = id.String()
		}
		boolExclude := types.NewQuery()
		boolExclude.Bool = types.NewBoolQuery()
		boolExclude.Bool.MustNot = []types.Query{*excludeQ}
		knnQuery.Filter = append(knnQuery.Filter, *boolExclude)
	}

	searchReq := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Knn(*knnQuery).
		Sort(buildSortOptions(sortFieldsImageId, sortorder.Asc)...).
		TrackScores(true).
		Size(pageSize)

	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchReq = searchReq.SearchAfter(vals...)
	}

	resp, err := searchReq.Do(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("GetDuplicatesByEmbeddingOrderByImageId query failed: %w", err)
	}

	resultsEntity := make([]*entity.ElasticImageMetaData, 0)
	for index, hit := range resp.Hits.Hits {
		if float64(*hit.Score_) < threshold {
			continue
		}
		item, err := unmarshalSearchResultToElasticEntity(index, resp)
		if err != nil {
			return nil, nil, fmt.Errorf("GetDuplicatesByEmbeddingOrderByImageId result unmarshall failed: %w", err)
		}
		if err = e.validate.Struct(item); err != nil {
			return nil, nil, fmt.Errorf("GetDuplicatesByEmbeddingOrderByImageId result validation failed: %w", err)
		}
		resultsEntity = append(resultsEntity, item)
	}

	e.slogger.InfoContext(ctx, "GetDuplicatesByEmbeddingOrderByImageId done", "count", len(resultsEntity))
	return resultsEntity, extractSortKey(resp), nil
}

func (e *ElasticMetadataStorageServiceImpl) DeleteByAccountId(ctx context.Context, accountIds []uuid.UUID) error {
	e.slogger.InfoContext(ctx, "DeleteByAccountId: delete request", "accountIds", accountIds)

	result, err := e.client.DeleteByQuery(e.indexName).
		Refresh(true).
		Query(e.accountIdsQuery(accountIds)).
		Do(ctx)

	if err != nil {
		return fmt.Errorf("DeleteByAccountId query failed: %w", err)
	}

	e.slogger.InfoContext(ctx, "DeleteByAccountId: delete response", "accountIds", accountIds, "deleted", result.Deleted)
	return nil
}

func (e *ElasticMetadataStorageServiceImpl) DeleteById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error {
	e.slogger.InfoContext(ctx, "DeleteById: delete request",
		"id", id)

	query := types.NewQuery()
	query.Bool = types.NewBoolQuery()
	query.Bool.Must = []types.Query{
		*e.idQuery(id),
		*e.accountIdsQuery(accountIds),
	}

	result, err := e.client.DeleteByQuery(e.indexName).
		Refresh(true).
		Query(query).
		Do(ctx)

	if err != nil {
		return fmt.Errorf("DeleteById query falied: %w", err)
	}

	e.slogger.InfoContext(ctx, "DeleteById: delete response", "id", id)
	e.slogger.DebugContext(ctx, "DeleteById: delete response details", "id", id, "result", result)
	return nil
}

func (e *ElasticMetadataStorageServiceImpl) GetById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*entity.ElasticImageMetaData, error) {
	e.slogger.InfoContext(ctx, "GetById: call",
		"id", id.String())

	query := types.NewQuery()

	query.Bool = types.NewBoolQuery()
	query.Bool.Must = []types.Query{
		*e.accountIdsQuery(accountIds),
		*e.idQuery(id),
	}

	result, err := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(query).
		SeqNoPrimaryTerm(true).
		Do(ctx)

	if err != nil {
		return nil, err
	}

	if len(result.Hits.Hits) == 0 {
		return nil, nil
	}

	data, err := unmarshalSearchResultToElasticEntity(0, result)
	if err != nil {
		return nil, fmt.Errorf("GetById result unmarshall failed: id: %s error: %w", id.String(), err)
	}
	data.SeqNo, data.PrimaryTerm = result.Hits.Hits[0].SeqNo_, result.Hits.Hits[0].PrimaryTerm_

	return data, e.validate.Struct(data)
}

func (e *ElasticMetadataStorageServiceImpl) GetDuplicatesByHash(
	ctx context.Context,
	accountIds []uuid.UUID,
	hash string,
	excludeIds []uuid.UUID,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	e.slogger.InfoContext(ctx, "GetDuplicatesByHash: call",
		"hash", hash)

	query := types.NewQuery()

	query.Bool = types.NewBoolQuery()
	query.Bool.Must = []types.Query{
		*e.accountIdsQuery(accountIds),
		*e.hashQuery(hash),
	}
	if len(excludeIds) > 0 {
		excludeQ := types.NewQuery()
		excludeQ.Ids = types.NewIdsQuery()
		excludeQ.Ids.Values = make([]string, len(excludeIds))
		for i, id := range excludeIds {
			excludeQ.Ids.Values[i] = id.String()
		}
		query.Bool.MustNot = []types.Query{*excludeQ}
	}

	searchRequest := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(query).
		Sort(buildSortOptions(sortFieldsImageId, sortorder.Desc)...).
		Size(pageSize)

	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchRequest = searchRequest.SearchAfter(vals...)
	}

	result, err := searchRequest.Do(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("elastic: failed to search_pipeline: response=%s : %w", render.Render(result), err)
	}

	resultsSize := len(result.Hits.Hits)
	if resultsSize == 0 {
		return []*entity.ElasticImageMetaData{}, nil, nil
	}

	data := make([]*entity.ElasticImageMetaData, resultsSize)
	for i := range resultsSize {
		item, err := unmarshalSearchResultToElasticEntity(i, result)
		if err != nil {
			return nil, nil, fmt.Errorf("GetDuplicatesByHash result unmarshall failed: id: %s error: %w", hash, err)
		}
		data[i] = item
	}

	return data, extractSortKey(result), nil
}

func (e *ElasticMetadataStorageServiceImpl) SearchHybridOrderByScore(
	ctx context.Context,
	accountIds []uuid.UUID,
	query string,
	embedding entity.EmbeddingItem,
	fuzziness string,
	tagBoost float32,
	filter entity.SearchFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	e.slogger.InfoContext(ctx, "SearchHybridOrderByScore start", "query", query, "tags", filter.Tags, "pageSize", pageSize)

	filters := e.filterQueries(filter)
	bm25Query := e.stringAndAccountQuery(accountIds, query, fuzziness, tagBoost)
	bm25Query.Bool.Filter = append(bm25Query.Bool.Filter, filters...)
	knnFilters := append([]types.Query{*e.accountIdsQuery(accountIds)}, filters...)
	knnQuery := e.embeddingV1KnnAllQueryWithFilters(embedding, knnFilters, hybridKnnK)

	searchReq := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(bm25Query).
		Knn(*knnQuery).
		Sort(buildSortOptions(sortFieldsScore, sortorder.Desc)...).
		TrackScores(true).
		Size(pageSize)

	if vals := searchAfterValues(sortKey); len(vals) > 0 {
		searchReq = searchReq.SearchAfter(vals...)
	}

	resp, err := searchReq.Do(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("SearchHybridOrderByScore query failed: %w", err)
	}

	resultsEntity := make([]*entity.ElasticImageMetaData, 0)
	for index := range resp.Hits.Hits {
		item, err := unmarshalSearchResultToElasticEntity(index, resp)
		if err != nil {
			return nil, nil, fmt.Errorf("SearchHybridOrderByScore result unmarshall failed: %w", err)
		}
		if err = e.validate.Struct(item); err != nil {
			return nil, nil, fmt.Errorf("SearchHybridOrderByScore result validation failed: %w", err)
		}
		resultsEntity = append(resultsEntity, item)
	}

	e.slogger.InfoContext(ctx, "SearchHybridOrderByScore done", "count", len(resultsEntity))
	return resultsEntity, extractSortKey(resp), nil
}

func (e *ElasticMetadataStorageServiceImpl) Save(ctx context.Context, file *entity.ElasticImageMetaData) error {
	return e.save(ctx, file, false)
}

func (e *ElasticMetadataStorageServiceImpl) SaveIfUnchanged(ctx context.Context, file *entity.ElasticImageMetaData) error {
	if file.SeqNo == nil || file.PrimaryTerm == nil {
		return fmt.Errorf("save if unchanged: id=%s was not read with its version", file.ImageId)
	}
	return e.save(ctx, file, true)
}

func (e *ElasticMetadataStorageServiceImpl) save(ctx context.Context, file *entity.ElasticImageMetaData, ifUnchanged bool) error {
	if err := checkEmbeddingVectors(file); err != nil {
		return err
	}
	file.Updated = time.Now().UnixMicro()

	req := e.client.
		Index(e.indexName).
		Document(file).
		Id(file.ImageId.String()).
		Refresh(refresh.True)
	if ifUnchanged {
		req = req.IfSeqNo(strconv.FormatInt(*file.SeqNo, 10)).IfPrimaryTerm(strconv.FormatInt(*file.PrimaryTerm, 10))
	}
	response, err := req.Do(ctx)

	var esErr *types.ElasticsearchError
	if ifUnchanged && errors.As(err, &esErr) && esErr.Status == http.StatusConflict {
		return fmt.Errorf("%w: id=%s", ErrDocumentChanged, file.ImageId)
	}
	if err != nil {
		return fmt.Errorf("save metadata document error: id=%s : %w", file.ImageId, err)
	}

	e.slogger.InfoContext(ctx, "Save metadata document",
		"id", file.ImageId)

	e.slogger.DebugContext(ctx, "Save metadata document details",
		"id", file.ImageId,
		"response", render.Render(response))

	return err
}

func (e *ElasticMetadataStorageServiceImpl) embeddingV1KnnAllQuery(
	img entity.EmbeddingItem,
	accountIdQuery *types.Query,
	count int,
) *types.KnnSearch {
	return e.embeddingV1KnnAllQueryWithFilters(img, []types.Query{*accountIdQuery}, count)
}

func (e *ElasticMetadataStorageServiceImpl) embeddingV1KnnAllQueryWithFilters(
	img entity.EmbeddingItem,
	filters []types.Query,
	count int,
) *types.KnnSearch {
	query := types.NewKnnSearch()
	query.Field = "EmbeddingList.Data"
	query.QueryVector = img.Data
	query.NumCandidates = helper.Addr(1000)
	query.K = helper.Addr(count)
	query.Filter = filters
	return query
}

func (e *ElasticMetadataStorageServiceImpl) typeQuery(t *entity.MetadataType) *types.Query {
	if t == nil {
		return nil
	}
	q := types.NewQuery()
	q.Match = map[string]types.MatchQuery{
		"Type": {Query: string(*t), Fuzziness: 0, Operator: &operator.And},
	}
	return q
}

// filterQueries are the filter clauses of a search filter: the media type
// and one term per tag, so a meme must have all the tags.
func (e *ElasticMetadataStorageServiceImpl) filterQueries(filter entity.SearchFilter) []types.Query {
	var queries []types.Query
	if tq := e.typeQuery(filter.Type); tq != nil {
		queries = append(queries, *tq)
	}
	for _, tag := range filter.Tags {
		tag = entity.NormalizeTagName(tag)
		if tag == "" {
			continue
		}
		q := types.NewQuery()
		q.Term = map[string]types.TermQuery{tagsField: {Value: tag}}
		queries = append(queries, *q)
	}
	return queries
}

func (e *ElasticMetadataStorageServiceImpl) accountIdsQuery(accountIds []uuid.UUID) *types.Query {
	values := make([]types.FieldValue, len(accountIds))
	for i, id := range accountIds {
		values[i] = id.String()
	}

	q := types.NewQuery()
	q.Terms = types.NewTermsQuery()
	q.Terms.TermsQuery = map[string]types.TermsQueryField{
		"AccountId": values,
	}
	return q
}

func (e *ElasticMetadataStorageServiceImpl) idQuery(
	id uuid.UUID,
) *types.Query {
	q1 := types.NewQuery()
	q1.Ids = types.NewIdsQuery()
	q1.Ids.Values = []string{id.String()}
	return q1
}
func (e *ElasticMetadataStorageServiceImpl) hashQuery(
	hash string,
) *types.Query {
	query := types.NewQuery()
	query.Match = map[string]types.MatchQuery{
		"Hash": {
			Query:     hash,
			Fuzziness: 0,
			Operator:  &operator.And,
		},
	}
	return query
}

func (e *ElasticMetadataStorageServiceImpl) stringAndAccountQuery(
	accountIds []uuid.UUID,
	queryString string,
	fuzziness string,
	tagBoost float32,
) *types.Query {
	resultQ := types.NewQuery()
	resultQ.Match = map[string]types.MatchQuery{
		"Result": {
			Query:     queryString,
			Fuzziness: fuzziness,
			Operator:  &operator.And,
		},
	}
	// A query word naming a tag finds the meme even if the text does not
	// match, and ranks a meme matching both higher.
	tagsQ := types.NewQuery()
	tagsQ.Match = map[string]types.MatchQuery{
		tagsTextField: {
			Query:     queryString,
			Fuzziness: fuzziness,
			Operator:  &operator.Or,
			Boost:     &tagBoost,
		},
	}

	query := types.NewQuery()
	query.Bool = types.NewBoolQuery()
	query.Bool.Must = []types.Query{*e.accountIdsQuery(accountIds)}
	query.Bool.Should = []types.Query{*resultQ, *tagsQ}
	query.Bool.MinimumShouldMatch = 1
	return query
}

func (e *ElasticMetadataStorageServiceImpl) unmarshalResults(result *search.Response) ([]*entity.ElasticImageMetaData, error) {
	resultsSize := len(result.Hits.Hits)
	results := make([]*entity.ElasticImageMetaData, resultsSize)

	for index := range resultsSize {
		item, err := unmarshalSearchResultToElasticEntity(index, result)
		if err != nil {
			return nil, fmt.Errorf("unmarshall failed: %w", err)
		}
		err = e.validate.Struct(item)
		if err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		results[index] = item
	}
	return results, nil
}

func unmarshalSearchResultToElasticEntity(i int, result *search.Response) (*entity.ElasticImageMetaData, error) {
	hits := result.Hits.Hits
	if len(hits) == 0 {
		return nil, nil
	}

	hit := hits[i]

	return unmarshalSourceDocument(hit.Source_)
}

func unmarshalSourceDocument(result json.RawMessage) (*entity.ElasticImageMetaData, error) {

	var document entity.ElasticImageMetaData
	err := json.Unmarshal(result, &document)
	return &document, err
}

func (e *ElasticMetadataStorageServiceImpl) GetRandom(
	ctx context.Context,
	accountIds []uuid.UUID,
	metadataType *entity.MetadataType,
) (*entity.ElasticImageMetaData, error) {
	query := types.NewQuery()
	query.Bool = types.NewBoolQuery()
	query.Bool.Filter = []types.Query{*e.accountIdsQuery(accountIds)}
	if metadataType != nil {
		typeQ := types.NewQuery()
		typeQ.Match = map[string]types.MatchQuery{
			"Type": {Query: string(*metadataType), Fuzziness: 0, Operator: &operator.And},
		}
		query.Bool.Filter = append(query.Bool.Filter, *typeQ)
	}

	countResp, err := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(query).
		Size(0).
		Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetRandom: count failed: %w", err)
	}
	total := countResp.Hits.Total.Value
	if total == 0 {
		return nil, nil
	}

	offset := rand.Intn(int(total))
	resp, err := e.client.Search().
		Index(e.indexName).
		Source_(e.source).
		Query(query).
		From(offset).
		Size(1).
		Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetRandom: search failed: %w", err)
	}

	results, err := e.unmarshalResults(resp)
	if err != nil {
		return nil, fmt.Errorf("GetRandom: unmarshal failed: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

func NewElasticMetadataStorage(
	cfg *conf.Config,
	validate *validator.Validate,
) (MetadataStorageService, error) {
	config := cfg.MetadataDb
	configEmbeddings := cfg.Extracting
	es8, _ := elasticsearch8.NewTypedClient(*config.Elastic)
	logger := slog.With("service", "ElasticMetadataStorage")
	indexExists, err := es8.Indices.
		Exists(config.Index).
		Do(context.Background())

	if err != nil {
		return nil, fmt.Errorf("failed to check if elastic index exists: %w", err)
	}

	if !indexExists {
		responseCreate, err := es8.Indices.
			Create(config.Index).
			Do(context.Background())

		logger.InfoContext(context.Background(), "Elastic create index",
			"index", config.Index,
			"response", render.Render(responseCreate),
			"error", err)
	}

	migrator, err := NewElasticMigrator(
		config.Elastic,
		metadataMigrationFS, "migrations/metadata",
		config.Index, MigrationHistoryIndex,
		map[string]string{
			"index": config.Index,
			"dims":  strconv.Itoa(configEmbeddings.EmbeddingDimensions),
		},
		logger,
	)
	if err != nil {
		return nil, fmt.Errorf("create metadata migrator failed: %w", err)
	}

	source, err := vectorSourceConfig(context.Background(), es8)
	if err != nil {
		return nil, err
	}
	logger.InfoContext(context.Background(), "Elastic source option", "requestVectors", source != nil)

	return &ElasticMetadataStorageServiceImpl{
		ElasticMigrator: migrator,
		client:          es8,
		indexName:       config.Index,
		validate:        validate,
		slogger:         logger,
		source:          source,
	}, nil
}

// vectorSourceConfig is the _source option that returns the dense vectors:
// exclude_vectors false from Elasticsearch 9 on, nil (the default) before,
// where the option is unknown and the vectors are returned anyway.
func vectorSourceConfig(ctx context.Context, client *elasticsearch8.TypedClient) (types.SourceConfig, error) {
	info, err := client.Info().Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("read elasticsearch version failed: %w", err)
	}
	major, _, _ := strings.Cut(info.Version.Int, ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return nil, fmt.Errorf("elasticsearch version %q: %w", info.Version.Int, err)
	}
	if n >= 9 {
		return map[string]any{"exclude_vectors": false}, nil
	}
	return nil, nil
}

// NewMetadataStorageService is the backend metadata-db.Backend names. Both
// implement ElasticMigrating: the Elasticsearch one runs its index
// migrations, the Postgres one checks its schema.
func NewMetadataStorageService(cfg *conf.Config, db *gorm.DB, validate *validator.Validate) (MetadataStorageService, error) {
	if cfg.MetadataDb.BackendOrDefault() == conf.MetadataBackendPostgres {
		return NewPostgresMetadataStorage(cfg, db, validate), nil
	}
	return NewElasticMetadataStorage(cfg, validate)
}

const renameTagScript = `if (ctx._source.Tags != null) {
  def tags = new ArrayList();
  for (def t : ctx._source.Tags) {
    def name = t == params.old ? params.new : t;
    if (!tags.contains(name)) { tags.add(name); }
  }
  ctx._source.Tags = tags;
}`

const removeTagScript = `if (ctx._source.Tags != null) { ctx._source.Tags.removeIf(t -> t == params.name); }`

func (e *ElasticMetadataStorageServiceImpl) RenameTag(ctx context.Context, oldName string, newName string) error {
	return e.updateTagged(ctx, oldName, renameTagScript, map[string]string{"old": oldName, "new": newName})
}

func (e *ElasticMetadataStorageServiceImpl) RemoveTag(ctx context.Context, name string) error {
	return e.updateTagged(ctx, name, removeTagScript, map[string]string{argName: name})
}

// updateTagged runs script on every meme that has the tag.
func (e *ElasticMetadataStorageServiceImpl) updateTagged(ctx context.Context, tag string, source string, params map[string]string) error {
	rawParams := make(map[string]json.RawMessage, len(params))
	for k, v := range params {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("update tag %q: marshal params failed: %w", tag, err)
		}
		rawParams[k] = b
	}
	q := types.NewQuery()
	q.Term = map[string]types.TermQuery{tagsField: {Value: tag}}

	resp, err := e.client.UpdateByQuery(e.indexName).
		Query(q).
		Script(&types.Script{Source: &source, Params: rawParams}).
		Conflicts(conflicts.Proceed).
		Refresh(true).
		Do(ctx)
	if err != nil {
		return fmt.Errorf("update tag %q failed: %w", tag, err)
	}
	if len(resp.Failures) > 0 {
		return fmt.Errorf("update tag %q failed for %d memes", tag, len(resp.Failures))
	}
	e.slogger.InfoContext(ctx, "updated tag in memes", "tag", tag, "updated", resp.Updated)
	return nil
}
